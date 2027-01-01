package voice

import (
	"context"
	"testing"
	"time"
)

type r199MultiUnwrapErr struct {
	err error
}

func (e *r199MultiUnwrapErr) Error() string {
	return "r199-multi: " + e.err.Error()
}

func (e *r199MultiUnwrapErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR199Comprehensive(t *testing.T) {
	states := []BridgeState{
		StateIdle, StateSpeaking, StateInterrupted, StateResuming,
		StateReconnecting, StateError, StateClosed,
	}

	for _, s := range states {
		if !isValidState(s) {
			t.Errorf("expected state %s to be valid", s)
		}
	}

	if isValidState(BridgeState("invalid-r199")) {
		t.Error("expected invalid state to return false")
	}

	// Test valid and invalid transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition")
	}
	if !isValidTransition(StateSpeaking, StateInterrupted) {
		t.Error("expected Speaking -> Interrupted transition")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle transition to be invalid")
	}
	if !isValidTransition(StateError, StateReconnecting) {
		t.Error("expected Error -> Reconnecting transition")
	}

	// Test Gemini API error detection and multi-level unwrap
	apiErr := &geminiAPIError{msg: "gemini rate limit r199"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped1 := &r199MultiUnwrapErr{err: apiErr}
	wrapped2 := &r199MultiUnwrapErr{err: wrapped1}

	if !hasNonNilGeminiAPIError(wrapped2, 0) {
		t.Error("expected deep wrapped error to be recognized")
	}

	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+2) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error on zero sleep: %v", err)
	}

	expiredCtx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond)

	if err := defaultSleep(expiredCtx, 10*time.Millisecond); err == nil {
		t.Error("expected error when sleeping with expired context")
	}
}
