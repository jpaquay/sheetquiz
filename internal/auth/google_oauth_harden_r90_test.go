package auth

import (
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGoogleOAuthHardenR90ClockSkewAndTokenEdges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r90",
		ClientSecret: "secret-r90",
		CookieKey:    []byte("cookie-key-r90-material-32bytes!!"),
		AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.googleapis.com/token",
		UserInfoURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		RevokeURL:    "https://oauth2.googleapis.com/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return base }

	t.Run("read_session_clock_skew_expired_boundary", func(t *testing.T) {
		// Expires exactly at now + 29s (< now + 30s buffer) -> should fail ReadSession
		sess := GoogleOAuthSession{
			Email:       "test@example.invalid",
			AccessToken: "ya29.dummy-token-r90",
			ExpiresAt:   base.Unix() + 29,
		}
		sealed, err := g.sealJSONWithAAD(sess, oauthAADSession)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})

		gotSess, ok := g.ReadSession(req)
		if ok || gotSess != nil {
			t.Fatalf("expected ReadSession to reject session expiring within 30s buffer, got ok=%v", ok)
		}
	})

	t.Run("read_session_clock_skew_valid_boundary", func(t *testing.T) {
		// Expires exactly at now + 31s (> now + 30s buffer) -> should pass ReadSession
		sess := GoogleOAuthSession{
			Email:       "test@example.invalid",
			AccessToken: "ya29.dummy-token-r90",
			ExpiresAt:   base.Unix() + 31,
		}
		sealed, err := g.sealJSONWithAAD(sess, oauthAADSession)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})

		gotSess, ok := g.ReadSession(req)
		if !ok || gotSess == nil {
			t.Fatalf("expected ReadSession to accept session expiring at +31s, got ok=%v", ok)
		}
	})

	t.Run("read_session_max_int64_overflow_guard", func(t *testing.T) {
		g.now = func() time.Time { return time.Unix(math.MaxInt64, 0).UTC() }
		sess := GoogleOAuthSession{
			Email:       "test@example.invalid",
			AccessToken: "ya29.dummy-token-r90",
			ExpiresAt:   math.MaxInt64,
		}
		sealed, err := g.sealJSONWithAAD(sess, oauthAADSession)
		if err != nil {
			t.Fatalf("seal: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})

		gotSess, ok := g.ReadSession(req)
		if ok || gotSess != nil {
			t.Fatalf("expected ReadSession to reject due to max int64 overflow guard, got ok=%v", ok)
		}
		g.now = func() time.Time { return base }
	})

	t.Run("is_valid_oauth_email_comprehensive", func(t *testing.T) {
		cases := []struct {
			email string
			want  bool
		}{
			{"", false},
			{"   ", false},
			{"user@example.invalid", true},
			{"user.name+tag@sub.example.invalid", true},
			{"@example.invalid", false},
			{"user@", false},
			{"user@ex@ample.invalid", false},
			{strings.Repeat("a", 250) + "@example.invalid", false},
			{"user@example.invalid\x00", false},
			{" user@example.invalid", false},
			{"user@example.invalid ", false},
			{"user\n@example.invalid", false},
		}
		for _, tc := range cases {
			if got := isValidOAuthEmail(tc.email); got != tc.want {
				t.Errorf("isValidOAuthEmail(%q) = %v, want %v", tc.email, got, tc.want)
			}
		}
	})

	t.Run("read_session_token_length_and_unsafe_chars", func(t *testing.T) {
		longToken := "ya29." + strings.Repeat("a", maxOAuthAccessTokenLen+1)
		sessLong := GoogleOAuthSession{
			Email:       "test@example.invalid",
			AccessToken: longToken,
			ExpiresAt:   base.Unix() + 300,
		}
		sealedLong, _ := g.sealJSONWithAAD(sessLong, oauthAADSession)
		reqLong := httptest.NewRequest(http.MethodGet, "/", nil)
		reqLong.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedLong})
		if _, ok := g.ReadSession(reqLong); ok {
			t.Fatal("expected ReadSession to reject oversized access token")
		}

		unsafeToken := "ya29.token\r\nwith\ncontrol"
		sessUnsafe := GoogleOAuthSession{
			Email:       "test@example.invalid",
			AccessToken: unsafeToken,
			ExpiresAt:   base.Unix() + 300,
		}
		sealedUnsafe, _ := g.sealJSONWithAAD(sessUnsafe, oauthAADSession)
		reqUnsafe := httptest.NewRequest(http.MethodGet, "/", nil)
		reqUnsafe.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedUnsafe})
		if _, ok := g.ReadSession(reqUnsafe); ok {
			t.Fatal("expected ReadSession to reject token with control characters")
		}
	})
}
