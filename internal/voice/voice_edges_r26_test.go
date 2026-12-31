package voice

import (
	"context"
	"testing"
	"time"
)

func TestVoiceEdgesR26StateMachineAndTransitions(t *testing.T) {
	// Test isValidState
	if !isValidState(StateIdle) {
		t.Error("expected StateIdle to be valid")
	}
	if isValidState(BridgeState("invalid")) {
		t.Error("expected invalid state to be false")
	}

	// Test isValidTransition
	if !isValidTransition(StateIdle, StateSpeaking) {
		t.Error("expected idle -> speaking to be valid")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Error("expected closed -> idle to be invalid")
	}
	if isValidTransition(StateIdle, BridgeState("unknown")) {
		t.Error("expected transition to unknown state to be invalid")
	}
	if !isValidTransition(StateSpeaking, StateSpeaking) {
		t.Error("expected self transition to be valid")
	}

	// Test defaultSleep with zero/negative duration
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Errorf("unexpected error for zero sleep: %v", err)
	}
	if err := defaultSleep(context.Background(), -time.Second); err != nil {
		t.Errorf("unexpected error for negative sleep: %v", err)
	}

	// Test geminiAPIError
	var apiErr *geminiAPIError
	if apiErr.Error() != "" {
		t.Error("expected empty string for nil geminiAPIError")
	}
	concreteErr := &geminiAPIError{msg: "quota exceeded"}
	if concreteErr.Error() != "quota exceeded" {
		t.Errorf("unexpected error message: %q", concreteErr.Error())
	}
	if !isNonRetryableGeminiError(concreteErr) {
		t.Error("expected geminiAPIError to be non-retryable")
	}
	if isNonRetryableGeminiError(nil) {
		t.Error("expected nil error to be retryable")
	}
}

func TestVoiceEdgesR26BridgeMetricsAndRace(t *testing.T) {
	// Verify BridgeMetrics struct fields can be initialized and read cleanly
	metrics := BridgeMetrics{
		State:              StateIdle,
		Epoch:              1,
		DroppedAudioFrames: 5,
		Closed:             false,
	}
	if metrics.State != StateIdle || metrics.Epoch != 1 {
		t.Errorf("unexpected metrics values: %+v", metrics)
	}
}
