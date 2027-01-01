package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r122CustomError struct {
	inner error
	msg   string
}

func (e *r122CustomError) Error() string { return e.msg }
func (e *r122CustomError) Unwrap() error { return e.inner }

func TestStatemachineHardenR122StatesAndErrors(t *testing.T) {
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
			t.Fatalf("expected state %q to be valid", s)
		}
		for _, next := range states {
			_ = isValidTransition(s, next)
		}
	}

	if isValidState("r122_invalid_state") {
		t.Fatal("expected r122_invalid_state to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini-api-error-r122"}
	var wrapped error = apiErr
	for i := 0; i < 30; i++ {
		wrapped = &r122CustomError{inner: wrapped, msg: "r122-wrap"}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect geminiAPIError through deep nesting")
	}
}

func TestStatemachineHardenR122ConcurrentAccess(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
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
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				s1 := states[j%len(states)]
				s2 := states[(j+1)%len(states)]
				_ = isValidState(s1)
				_ = isValidTransition(s1, s2)
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r122-signal"})
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(ctx, time.Millisecond)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
