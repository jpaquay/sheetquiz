package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r142MultiError struct {
	inner error
	msg   string
}

func (e *r142MultiError) Error() string { return fmt.Sprintf("r142-multi-error: %s", e.msg) }
func (e *r142MultiError) Unwrap() []error {
	if e.inner != nil {
		return []error{e.inner}
	}
	return nil
}

func TestStatemachineHardenR142StatesAndTransitions(t *testing.T) {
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

	if isValidState("r142_bogus_state") {
		t.Error("expected 'r142_bogus_state' to be invalid")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Error("expected transition from Closed to Speaking to be invalid")
	}
}

func TestStatemachineHardenR142ErrorUnwrapAndGeminiAPI(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-api-error-r142"}
	var wrapped error = apiErr
	for i := 0; i < 20; i++ {
		wrapped = &r142MultiError{inner: wrapped, msg: fmt.Sprintf("layer-%d", i)}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected isNonRetryableGeminiError to detect geminiAPIError through Unwrap nesting")
	}

	if !hasNonNilGeminiAPIError(wrapped, 25) {
		t.Error("expected hasNonNilGeminiAPIError to return true")
	}
	if hasNonNilGeminiAPIError(fmt.Errorf("plain r142 error"), 10) {
		t.Error("expected hasNonNilGeminiAPIError to return false for plain error")
	}
}

func TestStatemachineHardenR142SleepAndConcurrency(t *testing.T) {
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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r142-stress"})
				c, cancelCtx := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(c, time.Millisecond)
				cancelCtx()
			}
		}(i)
	}
	wg.Wait()
}
