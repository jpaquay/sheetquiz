package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r154MultiError struct {
	inner error
	msg   string
}

func (e *r154MultiError) Error() string { return fmt.Sprintf("r154-multi-error: %s", e.msg) }
func (e *r154MultiError) Unwrap() []error {
	if e.inner != nil {
		return []error{e.inner}
	}
	return nil
}

func TestStatemachineHardenR154BridgeStatesAndTransitions(t *testing.T) {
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

	if isValidState("r154_invalid_state") {
		t.Error("expected 'r154_invalid_state' to be invalid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected transition from Closed to Idle to be invalid")
	}
}

func TestStatemachineHardenR154ErrorUnwrapAndSleepEdges(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-api-error-r154"}
	var wrapped error = apiErr
	for i := 0; i < 15; i++ {
		wrapped = &r154MultiError{inner: wrapped, msg: fmt.Sprintf("layer-%d", i)}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected isNonRetryableGeminiError to detect geminiAPIError through Unwrap")
	}

	if !hasNonNilGeminiAPIError(wrapped, 20) {
		t.Error("expected hasNonNilGeminiAPIError to return true")
	}
	if hasNonNilGeminiAPIError(fmt.Errorf("plain r154 error"), 10) {
		t.Error("expected hasNonNilGeminiAPIError to return false for plain error")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 30*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)
}

func TestStatemachineHardenR154ConcurrentBridgeOperations(t *testing.T) {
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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r154-concurrent"})
			}
		}(i)
	}
	wg.Wait()
}
