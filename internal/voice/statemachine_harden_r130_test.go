package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r130CustomError struct {
	inner error
	msg   string
}

func (e *r130CustomError) Error() string { return "r130-custom-error" }
func (e *r130CustomError) Unwrap() []error {
	var errs []error
	if e.inner != nil {
		errs = append(errs, e.inner)
	}
	return errs
}

func TestStatemachineHardenR130StatesTransitionsAndErrors(t *testing.T) {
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

	if isValidState("r130_bogus_state") {
		t.Fatal("expected r130_bogus_state to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini-api-error-r130"}
	var wrapped error = apiErr
	for i := 0; i < 30; i++ {
		wrapped = &r130CustomError{inner: wrapped}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect geminiAPIError through multi-error Unwrap() []error nesting")
	}
}

func TestStatemachineHardenR130SleepAndConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	_ = defaultSleep(ctx, 120*time.Millisecond)
	_ = defaultSleep(ctx, 0)
	_ = defaultSleep(ctx, -time.Millisecond)

	var wg sync.WaitGroup
	workers := 36
	iterations := 220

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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "r130-concurrent-signal"})
				c, cancelCtx := context.WithTimeout(context.Background(), time.Millisecond)
				_ = defaultSleep(c, time.Millisecond)
				cancelCtx()
			}
		}(i)
	}
	wg.Wait()
}
