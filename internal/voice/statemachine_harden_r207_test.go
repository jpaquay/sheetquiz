package voice

import (
	"context"
	"testing"
	"time"
)

type r207WrappedErr struct {
	err error
}

func (e *r207WrappedErr) Error() string {
	return "r207-wrap: " + e.err.Error()
}

func (e *r207WrappedErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR207Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	for _, s := range states {
		if !isValidState(s) {
			t.Errorf("expected state %s to be valid", s)
		}
	}

	if isValidState(BridgeState("invalid-r207")) {
		t.Error("expected invalid state to return false")
	}

	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition")
	}
	if !isValidTransition(StateSpeaking, StateInterrupted) {
		t.Error("expected Speaking -> Interrupted transition")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle transition to be invalid")
	}

	apiErr := &geminiAPIError{msg: "gemini quota exceeded r207"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped1 := &r207WrappedErr{err: apiErr}
	wrapped2 := &r207WrappedErr{err: wrapped1}

	if !hasNonNilGeminiAPIError(wrapped2, 0) {
		t.Error("expected deep wrapped error recognition")
	}

	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+10) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error on zero sleep: %v", err)
	}

	ctxCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctxCanceled, 5*time.Millisecond); err == nil {
		t.Error("expected error when sleeping with canceled context")
	}
}
