package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r134CustomError struct {
	inner error
	msg   string
}

func (e *r134CustomError) Error() string { return "r134-custom-error" }
func (e *r134CustomError) Unwrap() []error {
	var errs []error
	if e.inner != nil {
		errs = append(errs, e.inner)
	}
	return errs
}

func TestStatemachineHardenR134StatesTransitionsAndErrors(t *testing.T) {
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

	if isValidState("r134_bogus_state") {
		t.Fatal("expected r134_bogus_state to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini-api-error-r134"}
	var wrapped error = apiErr
	for i := 0; i < 32; i++ {
		wrapped = &r134CustomError{inner: wrapped}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect geminiAPIError through multi-error Unwrap() []error nesting")
	}
}

func TestStatemachineHardenR134SleepAndConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 150*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)

	var wg sync.WaitGroup
	workers := 40
	iterations := 250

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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r134-concurrent-signal"})
				c, cancelCtx := context.WithTimeout(context.Background(), time.Millisecond)
				_ = defaultSleep(c, time.Millisecond)
				cancelCtx()
			}
		}(i)
	}
	wg.Wait()
}
