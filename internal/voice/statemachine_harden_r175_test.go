package voice

import (
	"context"
	"errors"
	"testing"
	"time"
)

type r175CustomUnwrapError struct {
	err error
}

func (e *r175CustomUnwrapError) Error() string {
	return "wrapped: " + e.err.Error()
}

func (e *r175CustomUnwrapError) Unwrap() error {
	return e.err
}

type r175MultiUnwrapError struct {
	errs []error
}

func (e *r175MultiUnwrapError) Error() string {
	return "multi"
}

func (e *r175MultiUnwrapError) Unwrap() []error {
	return e.errs
}

func TestStatemachineHardenR175ErrorUnwrapAndMetrics(t *testing.T) {
	// Test geminiAPIError unwrap chains (single, multi, and As)
	apiErr := &geminiAPIError{msg: "rate limit r175"}

	singleWrapped := &r175CustomUnwrapError{err: apiErr}
	if !isNonRetryableGeminiError(singleWrapped) {
		t.Error("expected single wrapped gemini error to be non-retryable")
	}

	multiWrapped := &r175MultiUnwrapError{errs: []error{errors.New("other"), apiErr}}
	if !isNonRetryableGeminiError(multiWrapped) {
		t.Error("expected multi wrapped gemini error to be non-retryable")
	}

	// Test max depth edge for hasNonNilGeminiAPIError
	if hasNonNilGeminiAPIError(apiErr, maxErrorUnwrapDepth+1) {
		t.Error("expected false when exceeding max error unwrap depth")
	}

	// Test defaultSleep and bridge states
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	time.Sleep(30 * time.Millisecond)
	err := defaultSleep(ctx, 50*time.Millisecond)
	if err == nil {
		t.Error("expected error when sleeping with expired context")
	}

	if !isValidState(StateReconnecting) {
		t.Error("expected StateReconnecting to be valid")
	}
	if !isValidTransition(StateReconnecting, StateResuming) {
		t.Error("expected Reconnecting -> Resuming to be valid")
	}
}
