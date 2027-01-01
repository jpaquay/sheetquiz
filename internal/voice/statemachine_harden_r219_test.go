package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

type r219CustomErr struct {
	msg string
	err error
}

func (e *r219CustomErr) Error() string {
	return e.msg
}

func (e *r219CustomErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR219Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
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

	apiErr := &geminiAPIError{msg: "gemini rate limit r219"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped := &r219CustomErr{msg: "outer r219", err: apiErr}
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
