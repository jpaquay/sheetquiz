package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthEdgesR12GoogleOAuthErrors(t *testing.T) {
	keyMat := strings.Repeat("a", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-test",
		ClientSecret: "client-secret-test",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// 1. Unconfigured OAuth callback
	unconfiguredOAuth, _ := NewGoogleOAuth(GoogleOAuthConfig{})
	req := httptest.NewRequest(http.MethodGet, "/callback", nil)
	rec := httptest.NewRecorder()
	unconfiguredOAuth.HandleCallback(nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 for unconfigured oauth callback, got %d", rec.Code)
	}

	// 2. Callback with missing state cookie
	req = httptest.NewRequest(http.MethodGet, "/callback?state=abc&code=xyz", nil)
	rec = httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Errorf("expected redirect for missing state cookie, got %d", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Location"), "oauth_error=missing_state") {
		t.Errorf("expected missing_state error in redirect location, got %q", rec.Header().Get("Location"))
	}

	// 3. Callback with error param
	req = httptest.NewRequest(http.MethodGet, "/callback?error=access_denied", nil)
	req.AddCookie(&http.Cookie{
		Name:  oauthStateCookieName,
		Value: "invalid-cookie-val",
	})
	rec = httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Errorf("expected redirect for invalid state / error param, got %d", rec.Code)
	}
}

func TestAuthEdgesR12SessionAndMAC(t *testing.T) {
	keyMat := strings.Repeat("b", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	// Test invalid verify with malformed token
	_, _, ok := signer.Verify("not-a-valid-token", "ROOM1")
	if ok {
		t.Error("expected verification to fail for malformed token")
	}

	// Test SignHost and Verify
	tok := signer.SignHost("ROOM1")
	role, pid, ok := signer.Verify(tok, "ROOM1")
	if !ok || role != RoleHost || pid != "" {
		t.Errorf("expected valid host token verification, got ok=%v role=%v pid=%v", ok, role, pid)
	}

	// Test Verify with wrong room
	_, _, ok = signer.Verify(tok, "ROOM2")
	if ok {
		t.Error("expected verification to fail for different room")
	}
}
