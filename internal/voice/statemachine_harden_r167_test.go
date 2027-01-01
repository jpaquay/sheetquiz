package voice

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStatemachineHardenR167Edges(t *testing.T) {
	// Test state validation and transitions
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if !isValidState(StateSpeaking) {
		t.Error("expected StateSpeaking to be valid")
	}
	if isValidState(BridgeState("invalid-state-r167")) {
		t.Error("expected invalid state to return false")
	}

	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected Idle -> Speaking transition to be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected Closed -> Idle transition to be invalid")
	}
	if !isValidTransition(StateSpeaking, StateSpeaking) {
		t.Error("expected self-transition to be valid")
	}

	// Test Gemini error unwrapping and classification
	apiErr := &geminiAPIError{msg: "api error r167"}
	if apiErr.Error() != "api error r167" {
		t.Errorf("unexpected error string: %s", apiErr.Error())
	}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("expected geminiAPIError to be non-retryable")
	}

	wrapped := errors.New("wrapped: " + apiErr.Error())
	_ = wrapped

	// Test defaultSleep with cancelled context and zero/negative duration
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := defaultSleep(ctx, 10*time.Millisecond)
	if err == nil {
		t.Error("expected context canceled error from defaultSleep")
	}

	errZero := defaultSleep(context.Background(), 0)
	if errZero != nil {
		t.Errorf("unexpected error for zero duration sleep: %v", errZero)
	}

	errNilCtx := defaultSleep(nil, 5*time.Millisecond)
	if errNilCtx != nil {
		t.Errorf("unexpected error for nil context sleep: %v", errNilCtx)
	}
}
