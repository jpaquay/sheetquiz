package qr

import (
	"net/http"
	"strings"
	"testing"
)

func TestQRHardenR96JoinURLTrustedVsUntrusted(t *testing.T) {
	// 1. Untrusted remote address (public IP): X-Forwarded headers must be ignored.
	reqUntrusted := httptestRequestWithRemote("http://original-host.invalid/path", "8.8.8.8:1234")
	reqUntrusted.Header.Set("X-Forwarded-Host", "spoofed-host.invalid")
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/spoofed-prefix")

	urlUntrusted := JoinURL(reqUntrusted, "", "ROOM1")
	// Should use original-host.invalid (or default/Host), http, no prefix
	if urlUntrusted == "" || strings.Contains(urlUntrusted, "spoofed") {
		t.Fatalf("expected untrusted proxy to ignore X-Forwarded headers, got %q", urlUntrusted)
	}

	// 2. Trusted proxy with comma-separated header sanitation
	reqTrusted := httptestRequestWithRemote("http://localhost/path", "127.0.0.1:1234")
	reqTrusted.Header.Set("X-Forwarded-Host", "proxy.example.invalid, evil.invalid")
	reqTrusted.Header.Set("X-Forwarded-Proto", "https, http")
	reqTrusted.Header.Set("X-Forwarded-Prefix", "/secure-prefix/, /other")

	urlTrusted := JoinURL(reqTrusted, "", "ROOM2")
	expected := "https://proxy.example.invalid/secure-prefix/?room=ROOM2"
	if urlTrusted != expected {
		t.Fatalf("expected %q, got %q", expected, urlTrusted)
	}
}

func TestQRHardenR96SanitizePublicBaseURLAdvanced(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"https://[2001:db8::1]:8443/base/", "https://[2001:db8::1]:8443/base"},
		{"http://example.com:8080", "http://example.com:8080"},
		{"https://example.com/path/../safe", ""}, // Path traversal .. is rejected
		{"https://example.com/path/./here", ""},
		{"https://example.com/%2e%2e/escape", ""},
		{"https://example.com?query=1", ""},
		{"https://example.com#frag", ""},
		{"ftp://example.com", ""},
		{"", ""},
	}
	for _, tc := range cases {
		got := sanitizePublicBaseURL(tc.input)
		if got != tc.want {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestQRHardenR96IfNoneMatchEdgeCases(t *testing.T) {
	etag := `"abc123xyz"`
	if !ifNoneMatchMatches(`  W/"abc123xyz"  , "other"`, etag) {
		t.Fatal("expected weak etag with whitespace to match")
	}
	if ifNoneMatchMatches(`"abc123xyz`, etag) {
		t.Fatal("malformed quoted etag should not match")
	}
	// Test max tags limit (32)
	var sb strings.Builder
	for i := 0; i < 40; i++ {
		sb.WriteString(`"tag-` + string(rune('a'+i%26)) + `",`)
	}
	sb.WriteString(`"abc123xyz"`)
	if ifNoneMatchMatches(sb.String(), etag) {
		t.Fatal("etag beyond max tags limit should not be checked / match")
	}
}

func httptestRequestWithRemote(rawURL, remoteAddr string) *http.Request {
	req, _ := http.NewRequest(http.MethodGet, rawURL, nil)
	req.RemoteAddr = remoteAddr
	req.Host = "original-host.invalid"
	return req
}
