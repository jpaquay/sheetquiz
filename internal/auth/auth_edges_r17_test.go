package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthEdgesR17GoogleOAuthUnconfiguredAndEdgePaths(t *testing.T) {
	// Test unconfigured GoogleOAuth HandleStart
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		CookieKey: []byte(strings.Repeat("k", 32)),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	if oauth.Configured() {
		t.Error("expected Configured() to be false when ClientID/ClientSecret are empty")
	}

	req := httptest.NewRequest(http.MethodGet, "/auth/start", nil)
	rec := httptest.NewRecorder()
	handler := oauth.HandleStart(nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected status 503 Service Unavailable, got %d", rec.Code)
	}

	// Test ReadSession and ClearSession with nil or empty request
	if sess, ok := oauth.ReadSession(nil); ok || sess != nil {
		t.Error("ReadSession(nil) should return nil, false")
	}

	oauth.ClearSession(rec, req)
}

func TestAuthEdgesR17SignerAndCookieEdges(t *testing.T) {
	keyMat := []byte(strings.Repeat("m", 32))
	signer, err := NewSigner(string(keyMat))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)

	room := "ROOM123"
	token := signer.SignHost(room)
	SetHostCookie(rec, req, token)

	role, _, ok := signer.Verify(token, room)
	if !ok || role != RoleHost {
		t.Errorf("signer verify failed: ok=%v, role=%s", ok, role)
	}
}
