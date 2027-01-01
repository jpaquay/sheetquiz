package voice

import (
	"context"
	"testing"
	"time"
)

type r179CustomUnwrapError struct {
	err error
}

func (e *r179CustomUnwrapError) Error() string {
	return "r179-wrapped: " + e.err.Error()
}

func (e *r179CustomUnwrapError) Unwrap() error {
	return e.err
}

func TestStatemachineHardenR179ErrorsAndTransitions(t *testing.T) {
	// Test state validation
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateSpeaking) {
		t.Error("expected StateSpeaking to be valid")
	}
	if isValidState(BridgeState("invalid-state-r179")) {
		t.Error("expected invalid-state-r179 to be invalid")
	}

	// Test transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking to be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle to be invalid")
	}

	// Test Gemini API error classification and unwrap
	apiErr := &geminiAPIError{msg: "resource exhausted r179"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected resource exhausted to be non-retryable")
	}

	wrapped := &r179CustomUnwrapError{err: apiErr}
	if !isNonRetryableGeminiError(wrapped) {
		t.Error("expected wrapped gemini error to be non-retryable")
	}

	if !hasNonNilGeminiAPIError(wrapped, 0) {
		t.Error("expected hasNonNilGeminiAPIError to find apiErr")
	}
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+1) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep edges
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	time.Sleep(20 * time.Millisecond)
	err := defaultSleep(ctx, 50*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with canceled/expired context")
	}

	errNeg := defaultSleep(context.Background(), -5*time.Second)
	if errNeg != nil {
		t.Errorf("unexpected error for negative sleep duration: %v", errNeg)
	}
}
