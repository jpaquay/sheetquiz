package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type r244SingleWrap struct {
	err error
}

func (e *r244SingleWrap) Error() string { return "r244-single" }
func (e *r244SingleWrap) Unwrap() error { return e.err }

type r244MultiWrap struct {
	errs []error
}

func (e *r244MultiWrap) Error() string   { return "r244-multi" }
func (e *r244MultiWrap) Unwrap() []error { return e.errs }

type r244AsErr struct {
	populate bool
	target   *geminiAPIError
}

func (e *r244AsErr) Error() string { return "r244-as" }
func (e *r244AsErr) As(dst any) bool {
	if p, ok := dst.(**geminiAPIError); ok {
		if e.populate {
			*p = e.target
		}
		return true
	}
	return false
}

func r244Nest(leaf error, depth int) error {
	cur := leaf
	for range depth {
		cur = &r244SingleWrap{err: cur}
	}
	return cur
}

func TestStatemachineHardenR244FullTransitionMatrix(t *testing.T) {
	valid := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}
	all := append(append([]BridgeState{}, valid...), "", BridgeState("unknown"))

	for _, s := range valid {
		if !isValidState(s) {
			t.Fatalf("expected valid state %q", s)
		}
	}
	if isValidState("") || isValidState("unknown") {
		t.Fatal("expected unknown/empty states to be invalid")
	}

	for _, from := range all {
		for _, to := range all {
			got := isValidTransition(from, to)
			want := isValidState(from) && isValidState(to) && from != StateClosed
			if from == StateError && to == StateInterrupted {
				want = false
			}
			if got != want {
				t.Errorf("isValidTransition(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestStatemachineHardenR244GeminiErrorUnwrapDepthCyclesAndAs(t *testing.T) {
	var nilAPI *geminiAPIError
	if nilAPI.Error() != "" {
		t.Fatalf("expected empty string from nil geminiAPIError, got %q", nilAPI.Error())
	}
	if isNonRetryableGeminiError(nil) {
		t.Fatal("expected nil error to be retryable")
	}
	if isNonRetryableGeminiError(nilAPI) {
		t.Fatal("expected typed-nil geminiAPIError to be retryable")
	}

	leaf := &geminiAPIError{msg: "non-retryable-r244"}
	if leaf.Error() != "non-retryable-r244" {
		t.Fatalf("unexpected error string: %q", leaf.Error())
	}

	// Exact maxErrorUnwrapDepth boundary: 64 allowed, 65 truncated.
	if !isNonRetryableGeminiError(r244Nest(leaf, maxErrorUnwrapDepth)) {
		t.Fatalf("expected depth %d to match", maxErrorUnwrapDepth)
	}
	if isNonRetryableGeminiError(r244Nest(leaf, maxErrorUnwrapDepth+1)) {
		t.Fatalf("expected depth %d to exceed maxErrorUnwrapDepth", maxErrorUnwrapDepth+1)
	}

	// Self-referential cycle must terminate cleanly.
	cyclic := &r244SingleWrap{}
	cyclic.err = cyclic
	if isNonRetryableGeminiError(cyclic) {
		t.Fatal("expected cyclic unrelated error to return false")
	}

	// Multi-unwrap with nil, unrelated, typed-nil, and real error.
	joinedNoHit := &r244MultiWrap{errs: []error{nil, errors.New("other"), nilAPI}}
	if isNonRetryableGeminiError(joinedNoHit) {
		t.Fatal("expected joined without non-nil geminiAPIError to return false")
	}
	joinedHit := &r244MultiWrap{errs: []error{nil, nilAPI, errors.New("other"), leaf}}
	if !isNonRetryableGeminiError(joinedHit) {
		t.Fatal("expected joined containing non-nil geminiAPIError to return true")
	}

	// As returning true with nil target vs non-nil target.
	if isNonRetryableGeminiError(&r244AsErr{populate: false}) {
		t.Fatal("expected As leaving target nil to return false")
	}
	if isNonRetryableGeminiError(&r244AsErr{populate: true, target: nil}) {
		t.Fatal("expected As setting typed nil to return false")
	}
	if !isNonRetryableGeminiError(&r244AsErr{populate: true, target: leaf}) {
		t.Fatal("expected As setting non-nil target to return true")
	}
}

func TestStatemachineHardenR244DefaultSleepBoundaries(t *testing.T) {
	if err := defaultSleep(nil, 0); err != nil {
		t.Fatalf("nil ctx zero duration: %v", err)
	}
	if err := defaultSleep(nil, -5*time.Millisecond); err != nil {
		t.Fatalf("nil ctx negative duration: %v", err)
	}
	if err := defaultSleep(nil, time.Millisecond); err != nil {
		t.Fatalf("nil ctx short duration: %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	// Canceled context must take precedence even when duration <= 0.
	if err := defaultSleep(canceled, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on zero duration, got %v", err)
	}
	if err := defaultSleep(canceled, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on positive duration, got %v", err)
	}

	deadlineCtx, dCancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer dCancel()
	if err := defaultSleep(deadlineCtx, 500*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}

	if err := defaultSleep(context.Background(), time.Millisecond); err != nil {
		t.Fatalf("expected nil on completed short sleep, got %v", err)
	}
}

func TestStatemachineHardenR244ConcurrentHelpersRace(t *testing.T) {
	leaf := &geminiAPIError{msg: "race-r244"}
	deepHit := r244Nest(leaf, maxErrorUnwrapDepth)
	deepMiss := r244Nest(leaf, maxErrorUnwrapDepth+1)
	cyclic := &r244SingleWrap{}
	cyclic.err = cyclic
	asHit := &r244AsErr{populate: true, target: leaf}
	multiHit := errors.Join(errors.New("plain"), leaf)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if !isValidTransition(StateIdle, StateSpeaking) {
				t.Error("expected idle->speaking valid")
			}
			if isValidTransition(StateClosed, StateClosed) {
				t.Error("expected closed->closed invalid")
			}
			if isValidTransition(StateError, StateInterrupted) {
				t.Error("expected error->interrupted invalid")
			}
			if !isNonRetryableGeminiError(deepHit) || !isNonRetryableGeminiError(asHit) || !isNonRetryableGeminiError(multiHit) {
				t.Error("expected non-retryable hits")
			}
			if isNonRetryableGeminiError(deepMiss) || isNonRetryableGeminiError(cyclic) {
				t.Error("expected non-retryable misses")
			}
			if idx%2 == 0 {
				if err := defaultSleep(canceled, 0); !errors.Is(err, context.Canceled) {
					t.Errorf("expected canceled error, got %v", err)
				}
			} else {
				if err := defaultSleep(nil, 0); err != nil {
					t.Errorf("expected nil error, got %v", err)
				}
			}
		}(i)
	}
	wg.Wait()
}
