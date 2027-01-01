package auth

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGoogleOAuthHardenR96NonceAndErrorEdges(t *testing.T) {
	t.Run("verify_id_token_nonce_malformed_and_mismatch", func(t *testing.T) {
		// Not 3 parts
		if err := verifyIDTokenNonce("part1.part2", "expected-nonce"); err == nil {
			t.Fatal("expected error for non-3-part id_token")
		}

		// Invalid base64 in payload
		if err := verifyIDTokenNonce("header.invalid-base64!.sig", "expected-nonce"); err == nil {
			t.Fatal("expected error for invalid base64 payload")
		}

		// Valid JSON payload but missing/mismatched nonce
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
		claimsBytes := []byte(`{"nonce":"wrong-nonce"}`)
		payload := base64.RawURLEncoding.EncodeToString(claimsBytes)
		sig := base64.RawURLEncoding.EncodeToString([]byte("dummysig"))

		token := header + "." + payload + "." + sig
		if err := verifyIDTokenNonce(token, "expected-nonce"); err == nil {
			t.Fatal("expected nonce mismatch error")
		}
	})

	t.Run("sanitize_oauth_error_advanced", func(t *testing.T) {
		cases := []struct {
			input string
			want  string
		}{
			{"access_denied", "access_denied"},
			{"invalid-request.v2", "invalid-request.v2"},
			{"error with spaces!", "oauth_error"},
			{"<script>alert(1)</script>", "oauth_error"},
			{strings.Repeat("a", 70), "oauth_error"},
			{"", "oauth_error"},
		}
		for _, tc := range cases {
			if got := sanitizeOAuthError(tc.input); got != tc.want {
				t.Errorf("sanitizeOAuthError(%q) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})

	t.Run("google_oauth_redirect_url_proxy_headers", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid-r96",
			ClientSecret: "secret-r96",
			CookieKey:    []byte("cookie-key-r96-material-32bytes!!"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
		req.Host = "internal.invalid"
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-Host", "public.example.invalid, spoofed.invalid")
		req.Header.Set("X-Forwarded-Proto", "https")

		redir := g.redirectURL(req)
		expected := "https://public.example.invalid/api/oauth/google/callback"
		if redir != expected {
			t.Fatalf("expected redirect URL %q, got %q", expected, redir)
		}
	})
}
