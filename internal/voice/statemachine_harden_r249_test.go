package voice

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type r249SingleWrap struct {
	err error
}

func (e *r249SingleWrap) Error() string { return "r249-single" }
func (e *r249SingleWrap) Unwrap() error { return e.err }

type r249MultiWrap struct {
	errs []error
}

func (e *r249MultiWrap) Error() string   { return "r249-multi" }
func (e *r249MultiWrap) Unwrap() []error { return e.errs }

type r249DualWrap struct {
	single error
	multi  []error
}

func (e *r249DualWrap) Error() string        { return "r249-dual" }
func (e *r249DualWrap) Unwrap() error        { return e.single }
func (e *r249DualWrap) UnwrapMulti() []error { return e.multi }

type r249UnwrapAndAs struct {
	err    error
	target *geminiAPIError
}

func (e *r249UnwrapAndAs) Error() string { return "r249-unwrap-and-as" }
func (e *r249UnwrapAndAs) Unwrap() error { return e.err }
func (e *r249UnwrapAndAs) As(dst any) bool {
	if p, ok := dst.(**geminiAPIError); ok && e.target != nil {
		*p = e.target
		return true
	}
	return false
}

func r249Chain(leaf error, depth int) error {
	cur := leaf
	for range depth {
		cur = &r249SingleWrap{err: cur}
	}
	return cur
}

func TestStatemachineHardenR249BranchDepthIsolationAndPrecedence(t *testing.T) {
	leaf := &geminiAPIError{msg: "r249-non-retryable"}

	// First branch exceeds maxErrorUnwrapDepth with unrelated error; sibling branch matches.
	// Proves depth counter is passed per branch and never leaks across siblings.
	tree := &r249MultiWrap{
		errs: []error{
			r249Chain(errors.New("deep-dead-end"), maxErrorUnwrapDepth+2),
			r249Chain(leaf, maxErrorUnwrapDepth-1), // +1 from r249MultiWrap == exact maxErrorUnwrapDepth
		},
	}
	if !isNonRetryableGeminiError(tree) {
		t.Fatal("expected sibling branch at exact maxErrorUnwrapDepth to match")
	}

	// Same tree with sibling one level too deep must return false.
	treeTooDeep := &r249MultiWrap{
		errs: []error{
			r249Chain(errors.New("deep-dead-end"), maxErrorUnwrapDepth+2),
			r249Chain(leaf, maxErrorUnwrapDepth), // +1 from r249MultiWrap == maxErrorUnwrapDepth+1
		},
	}
	if isNonRetryableGeminiError(treeTooDeep) {
		t.Fatal("expected sibling branch at maxErrorUnwrapDepth+1 to return false")
	}

	// Mixed single -> multi -> As chain at exact boundary 64 vs 65.
	asLeaf := &r249UnwrapAndAs{err: errors.New("unrelated"), target: leaf}
	mixedFit := r249Chain(&r249MultiWrap{errs: []error{errors.New("skip"), asLeaf}}, maxErrorUnwrapDepth-1)
	if !isNonRetryableGeminiError(mixedFit) {
		t.Fatal("expected mixed single->multi->As at depth 64 to match")
	}
	mixedMiss := r249Chain(&r249MultiWrap{errs: []error{errors.New("skip"), asLeaf}}, maxErrorUnwrapDepth)
	if isNonRetryableGeminiError(mixedMiss) {
		t.Fatal("expected mixed single->multi->As at depth 65 to return false")
	}

	// Unwrap() returning an unrelated error still falls through to As(any) bool.
	if !isNonRetryableGeminiError(asLeaf) {
		t.Fatal("expected fallback from unrelated Unwrap to As to match")
	}
	if isNonRetryableGeminiError(&r249UnwrapAndAs{err: errors.New("unrelated"), target: nil}) {
		t.Fatal("expected UnwrapAndAs with nil target to return false")
	}

	// Single unwrap takes priority and propagates clean match/non-match.
	dualMiss := &r249DualWrap{single: errors.New("plain"), multi: []error{leaf}}
	if isNonRetryableGeminiError(dualMiss) {
		t.Fatal("expected dual-wrap type using Unwrap() error to follow single unwrap")
	}
	dualHit := &r249DualWrap{single: leaf}
	if !isNonRetryableGeminiError(dualHit) {
		t.Fatal("expected dual-wrap single branch containing geminiAPIError to match")
	}
}

func TestStatemachineHardenR249MetricsJSONAndTransitionInvariants(t *testing.T) {
	if DefaultMaxReconnectAttempts <= 0 || DefaultMaxReconnectAttempts > MaxAllowedReconnectAttempts {
		t.Fatalf("unexpected reconnect attempt bounds: default=%d max=%d",
			DefaultMaxReconnectAttempts, MaxAllowedReconnectAttempts)
	}
	if DefaultReconnectBaseBackoff <= 0 || DefaultReconnectBaseBackoff > DefaultReconnectMaxBackoff {
		t.Fatalf("unexpected reconnect backoff bounds: base=%v max=%v",
			DefaultReconnectBaseBackoff, DefaultReconnectMaxBackoff)
	}
	if DefaultInterruptFlushSLA <= 0 {
		t.Fatalf("expected positive DefaultInterruptFlushSLA, got %v", DefaultInterruptFlushSLA)
	}

	// LastError omitempty check.
	clean := BridgeMetrics{State: StateIdle, Epoch: 7, TransitionCount: 3}
	cleanBytes, err := json.Marshal(clean)
	if err != nil {
		t.Fatalf("marshal clean metrics: %v", err)
	}
	if strings.Contains(string(cleanBytes), "last_error") {
		t.Fatalf("expected last_error omitted when empty: %s", string(cleanBytes))
	}

	withErr := BridgeMetrics{
		State:                StateError,
		Epoch:                9,
		InvalidTransitions:   2,
		OversizedAudioFrames: 4,
		MalformedJSONFrames:  5,
		LastInterruptFlush:   12 * time.Millisecond,
		LastError:            "sample failure",
		Closed:               false,
	}
	errBytes, err := json.Marshal(withErr)
	if err != nil {
		t.Fatalf("marshal error metrics: %v", err)
	}
	if !strings.Contains(string(errBytes), `"last_error":"sample failure"`) {
		t.Fatalf("expected last_error present: %s", string(errBytes))
	}
	var roundTrip BridgeMetrics
	if err := json.Unmarshal(errBytes, &roundTrip); err != nil {
		t.Fatalf("unmarshal metrics: %v", err)
	}
	if roundTrip != withErr {
		t.Fatalf("metrics round-trip mismatch: got %+v want %+v", roundTrip, withErr)
	}

	// Transition graph invariants.
	if len(validStateTransitions[StateClosed]) != 0 {
		t.Fatalf("expected StateClosed outbound map empty, got %+v", validStateTransitions[StateClosed])
	}
	nonTerminal := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming, StateReconnecting, StateError,
	}
	for _, s := range nonTerminal {
		if !isValidTransition(s, s) {
			t.Errorf("expected self-transition %q->%q valid", s, s)
		}
		if !isValidTransition(s, StateClosed) {
			t.Errorf("expected %q->closed valid", s)
		}
		if s != StateError && !isValidTransition(s, StateError) {
			t.Errorf("expected %q->error valid", s)
		}
	}
	if isValidTransition(StateError, StateInterrupted) {
		t.Error("expected error->interrupted invalid")
	}

	now := time.Now().UTC()
	tr := StateTransition{From: StateIdle, To: StateSpeaking, At: now}
	if tr.From != StateIdle || tr.To != StateSpeaking || !tr.At.Equal(now) {
		t.Fatalf("unexpected StateTransition: %+v", tr)
	}
}

func TestStatemachineHardenR249ConcurrentErrorTreeAndSleepRace(t *testing.T) {
	leaf := &geminiAPIError{msg: "race-r249"}
	treeHit := &r249MultiWrap{
		errs: []error{
			r249Chain(errors.New("miss"), maxErrorUnwrapDepth+1),
			&r249UnwrapAndAs{err: errors.New("other"), target: leaf},
		},
	}
	treeMiss := &r249MultiWrap{
		errs: []error{
			r249Chain(errors.New("miss"), maxErrorUnwrapDepth+1),
			r249Chain(leaf, maxErrorUnwrapDepth),
		},
	}

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for range 15 {
				if !isNonRetryableGeminiError(treeHit) {
					t.Error("expected concurrent treeHit match")
				}
				if isNonRetryableGeminiError(treeMiss) {
					t.Error("expected concurrent treeMiss false")
				}
				if isValidTransition(StateClosed, StateIdle) {
					t.Error("expected closed->idle invalid")
				}
				if !isValidTransition(StateReconnecting, StateResuming) {
					t.Error("expected reconnecting->resuming valid")
				}
				if idx%2 == 0 {
					if err := defaultSleep(nil, -time.Millisecond); err != nil {
						t.Errorf("expected nil for negative sleep, got %v", err)
					}
				} else {
					if err := defaultSleep(nil, 0); err != nil {
						t.Errorf("expected nil for zero sleep, got %v", err)
					}
				}
			}
		}(i)
	}
	wg.Wait()
}
