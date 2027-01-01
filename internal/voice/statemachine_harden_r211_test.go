package voice

import (
	"context"
	"sync"
	"testing"
)

type r211CustomErr struct {
	msg string
	err error
}

func (e *r211CustomErr) Error() string {
	return e.msg
}

func (e *r211CustomErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR211Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s := states[idx%len(states)]
			_ = isValidState(s)
			_ = isValidTransition(StateIdle, s)
		}(i)
	}
	wg.Wait()

	apiErr := &geminiAPIError{msg: "gemini quota r211"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped := &r211CustomErr{msg: "outer r211", err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be recognized")
	}

	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error on zero sleep: %v", err)
	}
}
