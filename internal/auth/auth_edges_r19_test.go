package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthEdgesR19ConfigurationAndSanitization(t *testing.T) {
	// Test NewGoogleOAuth with empty config
	goAuthEmpty, err := NewGoogleOAuth(GoogleOAuthConfig{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if goAuthEmpty.Configured() {
		t.Error("expected empty config not to be Configured()")
	}

	keyMat := strings.Repeat("k", 32)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id",
		ClientSecret: strings.Repeat("s", 32),
		CookieKey:    []byte(keyMat),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("unexpected error creating GoogleOAuth: %v", err)
	}

	if goAuth.Configured() != true {
		t.Error("expected Configured() to be true")
	}

	// Test sanitizeOAuthError and safeIAPError
	sanitizedErr := sanitizeOAuthError("some <script>alert(1)</script> error")
	if strings.Contains(sanitizedErr, "<script>") {
		t.Errorf("expected sanitized error, got %q", sanitizedErr)
	}

	iapErr := safeIAPError(errors.New("unauthorized iap access"))
	if iapErr == "" {
		t.Error("expected non-empty safe IAP error message")
	}

	// Test sanitizeReturnTo
	ret := sanitizeReturnTo("/host")
	if ret != "/host" {
		t.Errorf("expected /host, got %q", ret)
	}

	defaultRet := sanitizeReturnTo("/other")
	if defaultRet != "/" {
		t.Errorf("expected /, got %q", defaultRet)
	}

	// Test proxy addr and HTTPS helpers
	if IsTrustedProxyAddr("127.0.0.1:1234") != true {
		t.Error("expected localhost to be trusted proxy addr")
	}
	if IsTrustedProxyAddr("8.8.8.8:1234") != false {
		t.Error("expected public addr not to be trusted proxy")
	}

	req := httptest.NewRequest(http.MethodGet, "https://example.com", nil)
	if !IsHTTPS(req) {
		t.Error("expected IsHTTPS to be true for https request")
	}
}
