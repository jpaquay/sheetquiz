package voice

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestVoiceEdgesR19DecodingAndSanitization(t *testing.T) {
	// Test decodeBoundedPCM16 with valid/invalid base64
	_, err := decodeBoundedPCM16("not-base64!", 100)
	if err == nil {
		t.Error("expected error decoding invalid base64")
	}

	_, err = decodeBoundedPCM16("AQIDBA==", 2)
	if err == nil {
		t.Error("expected error when exceeding maxBase64Len")
	}

	pcm, err := decodeBoundedPCM16("AQIDBA==", 10)
	if err != nil {
		t.Fatalf("unexpected decode error: %v", err)
	}
	if len(pcm) != 4 {
		t.Errorf("expected 4 bytes, got %d", len(pcm))
	}

	// Test alignPCM16
	carry := []byte{0x01}
	chunk := []byte{0x02, 0x03, 0x04}
	aligned, nextCarry := alignPCM16(carry, chunk)
	if len(aligned) != 4 {
		t.Errorf("expected aligned length 4, got %d", len(aligned))
	}
	_ = nextCarry

	// Test sanitizeControlText and isValidResumeHandle
	cleaned := sanitizeControlText("hello\x00world\nscript", 20)
	if strings.Contains(cleaned, "\x00") {
		t.Errorf("expected control chars sanitized, got %q", cleaned)
	}

	if !isValidResumeHandle("valid-handle-123") {
		t.Error("expected valid resume handle")
	}
	if isValidResumeHandle("") {
		t.Error("expected empty resume handle to be invalid")
	}

	// Test error sanitization and non-retryable check
	cliErr := sanitizeClientVoiceError(errors.New("connection reset by peer"))
	if cliErr == "" {
		t.Error("expected non-empty client voice error")
	}

	nonRetry := isNonRetryableGeminiError(&geminiAPIError{msg: "invalid argument"})
	if !nonRetry {
		t.Error("expected geminiAPIError to be non-retryable")
	}

	// Test defaultSleep context cancellation
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sleepErr := defaultSleep(ctx, time.Second)
	if sleepErr == nil {
		t.Error("expected error when sleeping with canceled context")
	}
}
