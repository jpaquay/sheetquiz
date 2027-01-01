package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r231CustomErr struct {
	msg string
	err error
}

func (e *r231CustomErr) Error() string {
	return e.msg
}

func (e *r231CustomErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR231Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	var wg sync.WaitGroup
	for i := 0; i < 35; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s := states[idx%len(states)]
			_ = isValidState(s)
			_ = isValidTransition(StateIdle, s)
			_ = isValidTransition(s, StateClosed)
		}(i)
	}
	wg.Wait()

	apiErr := &geminiAPIError{msg: "gemini rate limit r231"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped := &r231CustomErr{msg: "outer r231", err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be recognized")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected non-nil gemini api error helper to return true")
	}

	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error on zero sleep: %v", err)
	}

	ctxCancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctxCancelled, 5*time.Millisecond); err == nil {
		t.Error("expected error when sleeping with canceled context")
	}
}
