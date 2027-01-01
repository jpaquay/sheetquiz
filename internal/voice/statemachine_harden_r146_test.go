package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r146MultiError struct {
	inner error
	msg   string
}

func (e *r146MultiError) Error() string { return fmt.Sprintf("r146-multi-error: %s", e.msg) }
func (e *r146MultiError) Unwrap() []error {
	if e.inner != nil {
		return []error{e.inner}
	}
	return nil
}

func TestStatemachineHardenR146StatesAndTransitions(t *testing.T) {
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

	if isValidState("r146_invalid_state") {
		t.Error("expected 'r146_invalid_state' to be invalid")
	}
	if isValidTransition(StateClosed, StateResuming) {
		t.Error("expected transition from Closed to Resuming to be invalid")
	}
}

func TestStatemachineHardenR146ErrorsAndSleep(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-api-error-r146"}
	var wrapped error = apiErr
	for i := 0; i < 15; i++ {
		wrapped = &r146MultiError{inner: wrapped, msg: fmt.Sprintf("layer-%d", i)}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected isNonRetryableGeminiError to detect geminiAPIError through Unwrap")
	}

	if !hasNonNilGeminiAPIError(wrapped, 20) {
		t.Error("expected hasNonNilGeminiAPIError to return true")
	}
	if hasNonNilGeminiAPIError(fmt.Errorf("plain r146 error"), 10) {
		t.Error("expected hasNonNilGeminiAPIError to return false for plain error")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 50*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)
}

func TestStatemachineHardenR146ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 150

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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r146-stress"})
				c, cancelCtx := context.WithTimeout(context.Background(), time.Millisecond)
				_ = defaultSleep(c, 2*time.Millisecond)
				cancelCtx()
			}
		}(i)
	}
	wg.Wait()
}
