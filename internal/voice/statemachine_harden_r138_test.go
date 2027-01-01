package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r138MultiError struct {
	inner error
	msg   string
}

func (e *r138MultiError) Error() string { return fmt.Sprintf("r138-multi-error: %s", e.msg) }
func (e *r138MultiError) Unwrap() []error {
	if e.inner != nil {
		return []error{e.inner}
	}
	return nil
}

func TestStatemachineHardenR138StatesAndTransitions(t *testing.T) {
	states := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}

	for _, s := range states {
		if !isValidState(s) {
			t.Errorf("expected state %q to be valid", s)
		}
		for _, next := range states {
			_ = isValidTransition(s, next)
		}
	}

	if isValidState("r138_invalid_state") {
		t.Error("expected 'r138_invalid_state' to be invalid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected transition from Closed to Idle to be invalid")
	}
}

func TestStatemachineHardenR138ErrorUnwrapAndGeminiAPI(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-api-error-r138"}
	var wrapped error = apiErr
	for i := 0; i < 20; i++ {
		wrapped = &r138MultiError{inner: wrapped, msg: fmt.Sprintf("layer-%d", i)}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected isNonRetryableGeminiError to detect geminiAPIError through Unwrap() []error nesting")
	}

	if !hasNonNilGeminiAPIError(wrapped, 25) {
		t.Error("expected hasNonNilGeminiAPIError to return true")
	}
	if hasNonNilGeminiAPIError(fmt.Errorf("plain error"), 10) {
		t.Error("expected hasNonNilGeminiAPIError to return false for plain error")
	}
}

func TestStatemachineHardenR138SleepAndConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 100*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)

	var wg sync.WaitGroup
	workers := 35
	iterations := 200

	states := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				s1 := states[j%len(states)]
				s2 := states[(j+1)%len(states)]
				_ = isValidState(s1)
				_ = isValidTransition(s1, s2)
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r138-stress"})
				c, cancelCtx := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(c, time.Millisecond)
				cancelCtx()
			}
		}(i)
	}
	wg.Wait()
}
