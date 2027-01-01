package voice

import (
	"context"
	"testing"
	"time"
)

type r191CustomWrapErr struct {
	err error
}

func (e *r191CustomWrapErr) Error() string {
	return "r191-wrap: " + e.err.Error()
}

func (e *r191CustomWrapErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR191Comprehensive(t *testing.T) {
	// Test state validation
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateSpeaking) {
		t.Error("expected StateSpeaking to be valid")
	}
	if isValidState(BridgeState("invalid-state-r191")) {
		t.Error("expected invalid-state-r191 to be invalid")
	}

	// Test state transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition to be valid")
	}
	if !isValidTransition(StateReconnecting, StateClosed) {
		t.Error("expected Reconnecting -> Closed transition to be valid")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Error("expected Closed -> Speaking transition to be invalid")
	}

	// Test Gemini error unwrap & classification
	apiErr := &geminiAPIError{msg: "quota exceeded r191"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected quota exceeded to be non-retryable gemini error")
	}

	wrapped := &r191CustomWrapErr{err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be recognized as non-retryable")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected hasNonNilGeminiAPIError to find apiErr in wrapped error")
	}
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+10) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond)

	err := defaultSleep(ctx, 30*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with expired context")
	}

	errZero := defaultSleep(context.Background(), 0)
	if errZero != nil {
		t.Errorf("unexpected error for zero sleep duration: %v", errZero)
	}
}
