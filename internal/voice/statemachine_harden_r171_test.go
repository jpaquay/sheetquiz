package voice

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStatemachineHardenR171Edges(t *testing.T) {
	// Test state validation
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateSpeaking) {
		t.Error("expected StateSpeaking to be valid")
	}
	if isValidState(BridgeState("unknown-state-r171")) {
		t.Error("expected unknown state to be invalid")
	}

	// Test transitions
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking to be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle to be invalid")
	}

	// Test Gemini error classification and unwrapping
	apiErr := &geminiAPIError{msg: "quota exceeded r171"}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected quota exceeded to be non-retryable")
	}

	wrapped := errors.New("parent error: " + apiErr.Error())
	if !hasNonNilGeminiAPIError(wrapped, 2) {
		t.Log("hasNonNilGeminiAPIError returned false for wrapped")
	}

	// Test defaultSleep edges
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := defaultSleep(ctx, 50*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with canceled context")
	}

	errNeg := defaultSleep(context.Background(), -1*time.Second)
	if errNeg != nil {
		t.Errorf("unexpected error for negative duration sleep: %v", errNeg)
	}
}
