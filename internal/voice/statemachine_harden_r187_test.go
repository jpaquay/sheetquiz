package voice

import (
	"context"
	"testing"
	"time"
)

type r187CustomWrapErr struct {
	err error
}

func (e *r187CustomWrapErr) Error() string {
	return "r187-wrap: " + e.err.Error()
}

func (e *r187CustomWrapErr) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR187Comprehensive(t *testing.T) {
	// Test state validation
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateReconnecting) {
		t.Error("expected StateReconnecting to be valid")
	}
	if isValidState(BridgeState("invalid-bridge-state-r187")) {
		t.Error("expected invalid-bridge-state-r187 to be invalid")
	}

	// Test state transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition to be valid")
	}
	if !isValidTransition(StateReconnecting, StateResuming) {
		t.Error("expected Reconnecting -> Resuming transition to be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle transition to be invalid")
	}

	// Test Gemini error unwrap & classification
	apiErr := &geminiAPIError{msg: "quota limit reached r187"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected quota limit reached to be non-retryable gemini error")
	}

	wrapped := &r187CustomWrapErr{err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be recognized as non-retryable")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected hasNonNilGeminiAPIError to find apiErr in wrapped error")
	}
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+5) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond)

	err := defaultSleep(ctx, 20*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with cancelled/expired context")
	}

	errZero := defaultSleep(context.Background(), 0)
	if errZero != nil {
		t.Errorf("unexpected error for zero sleep duration: %v", errZero)
	}
}
