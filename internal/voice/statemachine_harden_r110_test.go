package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r110UnwrapErr struct {
	err error
	msg string
}

func (e *r110UnwrapErr) Error() string { return e.msg }
func (e *r110UnwrapErr) Unwrap() error { return e.err }

func TestStatemachineHardenR110TransitionsAndErrors(t *testing.T) {
	if !isValidState(StateIdle) || !isValidState(StateSpeaking) || !isValidState(StateClosed) {
		t.Fatal("expected basic states to be valid")
	}
	if isValidState("unknown_state_r110") {
		t.Fatal("expected unknown state to be invalid")
	}

	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Fatal("expected idle -> speaking transition to be valid")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Fatal("expected closed -> speaking transition to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini-r110-fatal"}
	var wrapped error = apiErr
	for i := 0; i < 15; i++ {
		wrapped = &r110UnwrapErr{err: wrapped, msg: "wrap"}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect geminiAPIError through deep nesting")
	}
}

func TestStatemachineHardenR110ConcurrentAccess(t *testing.T) {
	var wg sync.WaitGroup
	workers := 20
	iterations := 100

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
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "err"})
				ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
				_ = defaultSleep(ctx, 2*time.Millisecond)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
