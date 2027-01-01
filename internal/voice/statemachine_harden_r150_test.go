package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r150MultiError struct {
	inner error
	msg   string
}

func (e *r150MultiError) Error() string { return fmt.Sprintf("r150-multi-error: %s", e.msg) }
func (e *r150MultiError) Unwrap() []error {
	if e.inner != nil {
		return []error{e.inner}
	}
	return nil
}

func TestStatemachineHardenR150StatesAndTransitions(t *testing.T) {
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

	if isValidState("r150_invalid_state") {
		t.Error("expected 'r150_invalid_state' to be invalid")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Error("expected transition from Closed to Speaking to be invalid")
	}
}

func TestStatemachineHardenR150ErrorsAndSleep(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-api-error-r150"}
	var wrapped error = apiErr
	for i := 0; i < 20; i++ {
		wrapped = &r150MultiError{inner: wrapped, msg: fmt.Sprintf("layer-%d", i)}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected isNonRetryableGeminiError to detect geminiAPIError through Unwrap")
	}

	if !hasNonNilGeminiAPIError(wrapped, 25) {
		t.Error("expected hasNonNilGeminiAPIError to return true")
	}
	if hasNonNilGeminiAPIError(fmt.Errorf("plain r150 error"), 10) {
		t.Error("expected hasNonNilGeminiAPIError to return false for plain error")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 40*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)
}

func TestStatemachineHardenR150ConcurrentStress(t *testing.T) {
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

				apiErr := &geminiAPIError{msg: fmt.Sprintf("err-%d-%d", w, j)}
				_ = isNonRetryableGeminiError(apiErr)
				_ = hasNonNilGeminiAPIError(apiErr, 5)

				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(ctx, time.Millisecond)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
