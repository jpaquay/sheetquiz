package voice

import (
	"context"
	"testing"
	"time"
)

type r203WrappedErr struct {
	err error
}

func (e *r203WrappedErr) Error() string {
	return "r203-wrap: " + e.err.Error()
}

func (e *r203WrappedErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR203Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	for _, s := range states {
		if !isValidState(s) {
			t.Errorf("expected state %s to be valid", s)
		}
	}

	if isValidState(BridgeState("bad-r203")) {
		t.Error("expected bad state to return false")
	}

	// Transition checks
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking")
	}
	if !isValidTransition(StateSpeaking, StateInterrupted) {
		t.Error("expected Speaking -> Interrupted")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Error("expected Closed -> Speaking to be invalid")
	}

	// Gemini API error handling & unwrap depth checks
	apiErr := &geminiAPIError{msg: "gemini rate limit 429 r203"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped1 := &r203WrappedErr{err: apiErr}
	wrapped2 := &r203WrappedErr{err: wrapped1}

	if !hasNonNilGeminiAPIError(wrapped2, 0) {
		t.Error("expected deep wrapped error recognition")
	}

	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+5) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// defaultSleep edges
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error on zero sleep: %v", err)
	}

	ctxCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctxCanceled, 10*time.Millisecond); err == nil {
		t.Error("expected error when sleeping with canceled context")
	}
}
