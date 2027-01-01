package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

type multiUnwrapError struct {
	errs []error
	msg  string
}

func (e *multiUnwrapError) Error() string   { return e.msg }
func (e *multiUnwrapError) Unwrap() []error { return e.errs }

type customAsError struct {
	target error
	msg    string
}

func (e *customAsError) Error() string { return e.msg }
func (e *customAsError) As(target any) bool {
	if p, ok := target.(**geminiAPIError); ok {
		*p = &geminiAPIError{msg: "as-extracted"}
		return true
	}
	return false
}

func TestVoiceHardenR80GeminiErrorUnwrapAndLimits(t *testing.T) {
	// 1. Nil and standard errors
	if isNonRetryableGeminiError(nil) {
		t.Fatal("nil error should not be non-retryable gemini error")
	}
	if isNonRetryableGeminiError(errors.New("generic error")) {
		t.Fatal("generic error should not be non-retryable gemini error")
	}

	// 2. Direct geminiAPIError
	direct := &geminiAPIError{msg: "direct api error"}
	if !isNonRetryableGeminiError(direct) {
		t.Fatal("direct geminiAPIError should be detected")
	}
	if direct.Error() != "direct api error" {
		t.Fatalf("unexpected error string: %s", direct.Error())
	}

	var nilApi *geminiAPIError
	if isNonRetryableGeminiError(nilApi) {
		t.Fatal("nil geminiAPIError pointer should return false")
	}

	// 3. Deeply wrapped error exceeding maxErrorUnwrapDepth (64)
	var deepErr error = &geminiAPIError{msg: "deep api error"}
	for i := 0; i < 70; i++ {
		deepErr = fmt.Errorf("wrap %d: %w", i, deepErr)
	}
	if isNonRetryableGeminiError(deepErr) {
		t.Fatal("exceeding maxErrorUnwrapDepth should return false")
	}

	// 4. Wrapped within depth limit
	var shallowErr error = &geminiAPIError{msg: "shallow api error"}
	for i := 0; i < 5; i++ {
		shallowErr = fmt.Errorf("wrap %d: %w", i, shallowErr)
	}
	if !isNonRetryableGeminiError(shallowErr) {
		t.Fatal("within depth limit should be detected")
	}

	// 5. Multi-unwrap []error
	multi := &multiUnwrapError{
		msg: "multi error",
		errs: []error{
			errors.New("other"),
			&geminiAPIError{msg: "nested in multi"},
		},
	}
	if !isNonRetryableGeminiError(multi) {
		t.Fatal("multi-unwrap containing geminiAPIError should be detected")
	}

	// 6. Custom As implementation
	casErr := &customAsError{msg: "custom as error"}
	if !isNonRetryableGeminiError(casErr) {
		t.Fatal("custom As implementation should extract geminiAPIError")
	}
}

func TestVoiceHardenR80DefaultSleepAndTransitions(t *testing.T) {
	ctx := context.Background()
	if err := defaultSleep(ctx, 0); err != nil {
		t.Fatalf("zero duration sleep error: %v", err)
	}
	if err := defaultSleep(ctx, -time.Second); err != nil {
		t.Fatalf("negative duration sleep error: %v", err)
	}

	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := defaultSleep(canceledCtx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx sleep error = %v, want context.Canceled", err)
	}

	// Test isValidState and isValidTransition across all states
	states := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
		BridgeState("unknown_state"),
	}

	for _, s := range states {
		expectedValid := s != BridgeState("unknown_state")
		if got := isValidState(s); got != expectedValid {
			t.Fatalf("isValidState(%q) = %v, want %v", s, got, expectedValid)
		}
	}

	// Test specific transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Fatal("idle -> speaking should be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Fatal("closed -> idle should be invalid")
	}
	if !isValidTransition(StateError, StateError) {
		t.Fatal("self transition on StateError should be valid")
	}
	if isValidTransition(BridgeState("unknown"), StateIdle) {
		t.Fatal("unknown from state should be invalid")
	}
	if isValidTransition(StateIdle, BridgeState("unknown")) {
		t.Fatal("unknown to state should be invalid")
	}
}

func TestVoiceHardenR80ConcurrentStatemachineRace(t *testing.T) {
	var wg sync.WaitGroup
	states := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}

	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				from := states[(seed+j)%len(states)]
				to := states[(seed+j+1)%len(states)]
				_ = isValidTransition(from, to)
				_ = isValidState(from)
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: fmt.Sprintf("err-%d-%d", seed, j)})
				_ = defaultSleep(context.Background(), time.Duration(j)*time.Microsecond)
			}
		}(i)
	}
	wg.Wait()
}
