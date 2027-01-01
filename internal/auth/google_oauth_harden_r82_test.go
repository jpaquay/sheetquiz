package auth

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGoogleOAuthHardenR82HandlersAndErrorsTable(t *testing.T) {
	base := time.Unix(1_770_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r82",
		ClientSecret: "secret-r82",
		CookieKey:    []byte("cookie-key-r82-material"),
		AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.googleapis.com/token",
		UserInfoURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		RevokeURL:    "https://oauth2.googleapis.com/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return base }

	unconf, err := NewGoogleOAuth(GoogleOAuthConfig{})
	if err != nil {
		t.Fatalf("NewGoogleOAuth unconf: %v", err)
	}

	t.Run("unconfigured_handle_start", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
		unconf.HandleStart(nil)(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 Service Unavailable, got %d", rec.Code)
		}
	})

	t.Run("unconfigured_handle_callback", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback", nil)
		unconf.HandleCallback(nil)(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 Service Unavailable, got %d", rec.Code)
		}
	})

	t.Run("handle_disconnect_clears_and_returns_json", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
		g.HandleDisconnect()(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Fatalf("expected JSON content type, got %q", ct)
		}
		var out map[string]any
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode disconnect json: %v", err)
		}
		if out["connected"] != false {
			t.Fatalf("expected connected: false, got %+v", out)
		}
	})

	t.Run("handle_callback_missing_state_cookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?code=test-code", nil)
		g.HandleCallback(nil)(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", rec.Code)
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=missing_state") {
			t.Fatalf("expected missing_state redirect, got %q", loc)
		}
	})

	t.Run("handle_callback_invalid_state_cookie", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?code=test-code", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: "invalid-sealed-state"})
		g.HandleCallback(nil)(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", rec.Code)
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=invalid_state") {
			t.Fatalf("expected invalid_state redirect, got %q", loc)
		}
	})

	t.Run("handle_callback_state_expired", func(t *testing.T) {
		sealed, err := g.sealJSONWithAAD(oauthStatePayload{
			State:        "state-123",
			CodeVerifier: "verifier-123",
			ReturnTo:     "/",
			ExpiresAt:    base.Unix() - 10,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?code=test-code&state=state-123", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealed})
		g.HandleCallback(nil)(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", rec.Code)
		}
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=state_expired") {
			t.Fatalf("expected state_expired redirect, got %q", loc)
		}
	})

	t.Run("handle_callback_state_mismatch", func(t *testing.T) {
		sealed, err := g.sealJSONWithAAD(oauthStatePayload{
			State:        "state-123",
			CodeVerifier: "verifier-123",
			ReturnTo:     "/",
			ExpiresAt:    base.Unix() + 300,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?code=test-code&state=wrong-state", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealed})
		g.HandleCallback(nil)(rec, req)
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=state_mismatch") {
			t.Fatalf("expected state_mismatch redirect, got %q", loc)
		}
	})

	t.Run("handle_callback_oauth_error_param", func(t *testing.T) {
		sealed, err := g.sealJSONWithAAD(oauthStatePayload{
			State:        "state-123",
			CodeVerifier: "verifier-123",
			ReturnTo:     "/",
			ExpiresAt:    base.Unix() + 300,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=state-123&error=access_denied", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealed})
		g.HandleCallback(nil)(rec, req)
		if loc := rec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=access_denied") {
			t.Fatalf("expected access_denied redirect, got %q", loc)
		}
	})
}

func TestGoogleOAuthHardenR82VerifyIDTokenNonceEdgeCases(t *testing.T) {
	buildIDToken := func(claims any) string {
		h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
		p, _ := json.Marshal(claims)
		b := base64.RawURLEncoding.EncodeToString(p)
		return h + "." + b + ".dummy-sig"
	}

	t.Run("empty_nonce_or_token", func(t *testing.T) {
		if err := verifyIDTokenNonce("", "nonce-123"); err == nil {
			t.Fatal("expected error for empty token")
		}
		if err := verifyIDTokenNonce("a.b.c", ""); err == nil {
			t.Fatal("expected error for empty expected nonce")
		}
		if err := verifyIDTokenNonce(strings.Repeat("a", maxOAuthIDTokenLen+1), "nonce-123"); err == nil {
			t.Fatal("expected error for oversized token")
		}
		if err := verifyIDTokenNonce("a.b", "nonce-123"); err == nil {
			t.Fatal("expected error for malformed token parts")
		}
	})

	t.Run("nonce_match_and_mismatch", func(t *testing.T) {
		tok := buildIDToken(map[string]any{"nonce": "expected-nonce"})
		if err := verifyIDTokenNonce(tok, "expected-nonce"); err != nil {
			t.Fatalf("unexpected error for matching nonce: %v", err)
		}
		if err := verifyIDTokenNonce(tok, "wrong-nonce"); err == nil {
			t.Fatal("expected error for nonce mismatch")
		}
	})
}
