package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r114CustomError struct {
	inner error
	msg   string
}

func (e *r114CustomError) Error() string { return e.msg }
func (e *r114CustomError) Unwrap() error { return e.inner }

func TestStatemachineHardenR114StatesAndErrors(t *testing.T) {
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
			// check that validation doesn't panic
			_ = isValidTransition(s, next)
		}
	}

	if isValidState("r114_invalid_state") {
		t.Fatal("expected r114_invalid_state to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini-api-error-r114"}
	var wrapped error = apiErr
	for i := 0; i < 20; i++ {
		wrapped = &r114CustomError{inner: wrapped, msg: "wrap-layer"}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect geminiAPIError through deep nesting")
	}
}

func TestStatemachineHardenR114ConcurrentAccess(t *testing.T) {
	var wg sync.WaitGroup
	workers := 24
	iterations := 120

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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "error-signal"})
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(ctx, time.Millisecond)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
