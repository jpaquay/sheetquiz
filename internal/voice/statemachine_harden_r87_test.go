package voice

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

type customUnwrapErr struct {
	err error
	msg string
}

func (e *customUnwrapErr) Error() string { return e.msg }
func (e *customUnwrapErr) Unwrap() error { return e.err }

func TestStatemachineHardenR87ErrorAndTransitionMatrix(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini rate limit"}
	wrapped := &customUnwrapErr{err: apiErr, msg: "wrapped error"}
	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to detect wrapped geminiAPIError")
	}

	if isNonRetryableGeminiError(nil) {
		t.Fatal("nil error should not be non-retryable")
	}

	var deep error = apiErr
	for i := 0; i < 70; i++ {
		deep = &customUnwrapErr{err: deep, msg: fmt.Sprintf("depth-%d", i)}
	}
	if isNonRetryableGeminiError(deep) {
		t.Fatal("exceeding max depth should return false")
	}

	allStates := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}

	for _, from := range allStates {
		if !isValidState(from) {
			t.Fatalf("expected state %q to be valid", from)
		}
		for _, to := range allStates {
			valid := isValidTransition(from, to)
			if from == StateClosed && valid {
				t.Fatalf("transition from Closed to %q should be invalid", to)
			}
			if from == to && from != StateClosed && !valid {
				t.Fatalf("self-transition for %q should be valid", from)
			}
			if from == StateClosed && from == to && valid {
				t.Fatalf("self-transition for Closed should be invalid")
			}
		}
	}

	if isValidState(BridgeState("invalid_bridge_state")) {
		t.Fatal("unknown state should be invalid")
	}
	if isValidTransition(BridgeState("invalid"), StateIdle) {
		t.Fatal("invalid from state should return false")
	}
	if isValidTransition(StateIdle, BridgeState("invalid")) {
		t.Fatal("invalid to state should return false")
	}
}

func TestStatemachineHardenR87ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	states := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}

	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(seed int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				from := states[(seed+j)%len(states)]
				to := states[(seed+j+2)%len(states)]
				_ = isValidTransition(from, to)
				_ = isValidState(from)
				_ = isNonRetryableGeminiError(&geminiAPIError{msg: fmt.Sprintf("err-%d", seed)})
				_ = defaultSleep(context.Background(), time.Duration(j)*time.Microsecond)
			}
		}(i)
	}
	wg.Wait()
}
