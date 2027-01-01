package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGoogleOAuthHardenR103Edges(t *testing.T) {
	t.Run("valid_is_oauth_email", func(t *testing.T) {
		if !isValidOAuthEmail("user@example.com") {
			t.Error("expected user@example.com to be valid")
		}
		if isValidOAuthEmail("invalid-email") {
			t.Error("expected invalid-email to be invalid")
		}
		if isValidOAuthEmail("") {
			t.Error("expected empty email to be invalid")
		}
	})

	t.Run("unsafe_oauth_token_char", func(t *testing.T) {
		if !hasUnsafeOAuthTokenChar("token\nwith\nnewlines") {
			t.Error("expected token with newlines to be unsafe")
		}
		if hasUnsafeOAuthTokenChar("abcdefABCDEF1234567890-._~") {
			t.Error("expected standard token chars to be safe")
		}
	})

	t.Run("sanitize_host_header", func(t *testing.T) {
		got := sanitizeHostHeader("example.com:8080, malicious.invalid")
		if got != "example.com:8080" {
			t.Errorf("sanitizeHostHeader = %q, want %q", got, "example.com:8080")
		}
		if sanitizeHostHeader("   ") != "" {
			t.Error("expected empty or invalid host header to be sanitized to empty")
		}
	})

	t.Run("constant_time_equal_fold", func(t *testing.T) {
		if !constantTimeEqualFold("ABC", "abc") {
			t.Error("expected case-insensitive equality")
		}
		if constantTimeEqualFold("ABC", "xyz") {
			t.Error("expected different strings to be unequal")
		}
	})

	t.Run("sanitize_return_to", func(t *testing.T) {
		if sanitizeReturnTo("/host") != "/host" {
			t.Errorf("expected /host, got %q", sanitizeReturnTo("/host"))
		}
		if got := sanitizeReturnTo("/other"); got != "/" {
			t.Errorf("expected /, got %q", got)
		}
	})

	t.Run("random_url_token_length", func(t *testing.T) {
		tok, err := randomURLToken(16)
		if err != nil {
			t.Fatalf("randomURLToken: %v", err)
		}
		if len(tok) < 16 {
			t.Errorf("token length %d too short", len(tok))
		}
	})

	t.Run("seal_open_json_aad_roundtrip", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r103",
			ClientSecret: "client-secret-r103",
			CookieKey:    []byte("cookie-key-r103-material-32bytes!!"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		type testData struct {
			Val string `json:"val"`
		}

		orig := testData{Val: "hello-r103"}
		sealed, err := g.sealJSONWithAAD(orig, "aad-context")
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}

		var restored testData
		if err := g.openJSONWithAAD(sealed, &restored, "aad-context"); err != nil {
			t.Fatalf("openJSONWithAAD: %v", err)
		}
		if restored.Val != orig.Val {
			t.Errorf("got %q, want %q", restored.Val, orig.Val)
		}

		// Wrong AAD should fail
		if err := g.openJSONWithAAD(sealed, &restored, "wrong-aad"); err == nil {
			t.Error("expected decryption failure with wrong AAD")
		}
	})

	t.Run("google_oauth_handle_disconnect", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r103",
			ClientSecret: "client-secret-r103",
			CookieKey:    []byte("cookie-key-r103-material-32bytes!!"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
		rec := httptest.NewRecorder()
		g.HandleDisconnect().ServeHTTP(rec, req)

		if rec.Code != http.StatusFound && rec.Code != http.StatusOK {
			t.Errorf("unexpected status code %d", rec.Code)
		}
	})

	t.Run("revoke_token_best_effort", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r103",
			ClientSecret: "client-secret-r103",
			CookieKey:    []byte("cookie-key-r103-material-32bytes!!"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		// Should not panic on empty token
		g.revokeTokenBestEffort(context.Background(), "")
		g.revokeTokenBestEffort(context.Background(), "dummy-token-r103")
	})
}
