package voice

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVoiceEdgesR14GeminiAPIErrorAndConfigEdges(t *testing.T) {
	var nilErr *geminiAPIError
	if nilErr.Error() != "" {
		t.Errorf("expected empty string for nil geminiAPIError, got %q", nilErr.Error())
	}

	apiErr := &geminiAPIError{msg: "fatal api error"}
	if apiErr.Error() != "fatal api error" {
		t.Errorf("unexpected error message: %q", apiErr.Error())
	}

	if isNonRetryableGeminiError(nil) {
		t.Error("nil error should not be non-retryable")
	}
	if !isNonRetryableGeminiError(apiErr) {
		t.Error("geminiAPIError should be non-retryable")
	}
	if isNonRetryableGeminiError(errors.New("standard error")) {
		t.Error("standard error should be retryable")
	}
}

func TestVoiceEdgesR14ServiceEdgeHandlers(t *testing.T) {
	s := NewService(Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	})
	defer s.Close()

	req := httptest.NewRequest(http.MethodGet, "/voice/status", nil)
	rec := httptest.NewRecorder()
	s.HandleStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK for HandleStatus, got %d", rec.Code)
	}
}
