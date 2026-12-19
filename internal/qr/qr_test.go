package qr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJoinURLSanitizesForwardedHeaders(t *testing.T) {
	// Malicious X-Forwarded-Proto, X-Forwarded-Host, and X-Forwarded-Prefix must be ignored.
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/ABC123/qr", nil)
	req.Host = "quiz.example.com"
	req.Header.Set("X-Forwarded-Proto", "javascript")
	req.Header.Set("X-Forwarded-Host", "evil.com@quiz.example.com/phish")
	req.Header.Set("X-Forwarded-Prefix", "//evil.com/../../pwn")

	got := JoinURL(req, "", "ABC123")
	if !strings.HasPrefix(got, "https://quiz.example.com/?room=ABC123") {
		t.Fatalf("JoinURL did not sanitize injected headers: %q", got)
	}

	// Valid reverse-proxy headers are preserved cleanly.
	reqOK := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/rooms/XYZ999/qr", nil)
	reqOK.Host = "127.0.0.1:8080"
	reqOK.Header.Set("X-Forwarded-Proto", "https")
	reqOK.Header.Set("X-Forwarded-Host", "play.example.com")
	reqOK.Header.Set("X-Forwarded-Prefix", "/quiz")

	gotOK := JoinURL(reqOK, "", "XYZ999")
	if gotOK != "https://play.example.com/quiz/?room=XYZ999" {
		t.Fatalf("JoinURL valid proxy headers = %q, want https://play.example.com/quiz/?room=XYZ999", gotOK)
	}
}
