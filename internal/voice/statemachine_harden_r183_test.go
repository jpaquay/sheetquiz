package voice

import (
	"context"
	"testing"
	"time"
)

type r183CustomUnwrapError struct {
	err error
}

func (e *r183CustomUnwrapError) Error() string {
	return "r183-wrapped: " + e.err.Error()
}

func (e *r183CustomUnwrapError) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR183Edges(t *testing.T) {
	// Test state validity
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateSpeaking) {
		t.Error("expected StateSpeaking to be valid")
	}
	if isValidState(BridgeState("invalid-state-r183")) {
		t.Error("expected invalid-state-r183 to be invalid")
	}

	// Test transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking to be valid")
	}
	if isValidTransition(StateClosed, StateSpeaking) {
		t.Error("expected Closed -> Speaking to be invalid")
	}

	// Test Gemini error classification and unwrap
	apiErr := &geminiAPIError{msg: "quota exceeded r183"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected quota exceeded to be non-retryable")
	}

	wrapped := &r183CustomUnwrapError{err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be non-retryable")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected hasNonNilGeminiAPIError to find apiErr")
	}
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+2) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer cancel()

	time.Sleep(10 * time.Millisecond)
	err := defaultSleep(ctx, 30*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with expired context")
	}

	errZero := defaultSleep(context.Background(), 0)
	if errZero != nil {
		t.Errorf("unexpected error for zero sleep duration: %v", errZero)
	}
}
