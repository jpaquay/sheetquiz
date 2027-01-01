package voice

import (
	"context"
	"testing"
	"time"
)

type r195CustomWrapErr struct {
	err error
}

func (e *r195CustomWrapErr) Error() string {
	return "r195-wrap: " + e.err.Error()
}

func (e *r195CustomWrapErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR195Comprehensive(t *testing.T) {
	// Test state validation
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateError) {
		t.Error("expected StateError to be valid")
	}
	if isValidState(BridgeState("invalid-r195")) {
		t.Error("expected invalid state to be invalid")
	}

	// Test transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition")
	}
	if !isValidTransition(StateSpeaking, StateInterrupted) {
		t.Error("expected Speaking -> Interrupted transition")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle transition to be invalid (Closed is terminal)")
	}

	// Test Gemini error detection & unwrap depth
	apiErr := &geminiAPIError{msg: "quota r195"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected non-retryable gemini error")
	}

	wrapped := &r195CustomWrapErr{err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be recognized")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected hasNonNilGeminiAPIError to find underlying apiErr")
	}
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+5) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	expiredCtx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()
	time.Sleep(3 * time.Millisecond)

	err := defaultSleep(expiredCtx, 20*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with expired context")
	}

	if errZero := defaultSleep(context.Background(), 0); errZero != nil {
		t.Errorf("unexpected error for zero sleep: %v", errZero)
	}
}
