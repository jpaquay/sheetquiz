package auth

import (
	"crypto/tls"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGoogleOAuthHardenR76NewAndConfiguredTable(t *testing.T) {
	cases := []struct {
		name           string
		cfg            GoogleOAuthConfig
		wantConfigured bool
		wantAuthURL    string
		wantTokenURL   string
		wantUserURL    string
		wantRevokeURL  string
	}{
		{
			name:           "empty_defaults",
			cfg:            GoogleOAuthConfig{},
			wantConfigured: false,
			wantAuthURL:    DefaultGoogleAuthURL,
			wantTokenURL:   DefaultGoogleTokenURL,
			wantUserURL:    DefaultGoogleUserURL,
			wantRevokeURL:  DefaultGoogleRevokeURL,
		},
		{
			name: "whitespace_urls_fallback_to_defaults",
			cfg: GoogleOAuthConfig{
				ClientID:     "  ",
				ClientSecret: "dummy-secret-r76",
				AuthURL:      " \t\n ",
				TokenURL:     "   ",
				UserInfoURL:  "\r\n",
				RevokeURL:    " ",
			},
			wantConfigured: false,
			wantAuthURL:    DefaultGoogleAuthURL,
			wantTokenURL:   DefaultGoogleTokenURL,
			wantUserURL:    DefaultGoogleUserURL,
			wantRevokeURL:  DefaultGoogleRevokeURL,
		},
		{
			name: "missing_secret_not_configured",
			cfg: GoogleOAuthConfig{
				ClientID:     "cid-r76",
				ClientSecret: "   ",
			},
			wantConfigured: false,
			wantAuthURL:    DefaultGoogleAuthURL,
			wantTokenURL:   DefaultGoogleTokenURL,
			wantUserURL:    DefaultGoogleUserURL,
			wantRevokeURL:  DefaultGoogleRevokeURL,
		},
		{
			name: "configured_with_trimmed_custom_urls",
			cfg: GoogleOAuthConfig{
				ClientID:     "  cid-r76  ",
				ClientSecret: "  dummy-secret-r76  ",
				AuthURL:      " https://oauth.example.invalid/auth ",
				TokenURL:     " https://oauth.example.invalid/token ",
				UserInfoURL:  " https://oauth.example.invalid/userinfo ",
				RevokeURL:    " https://oauth.example.invalid/revoke ",
				CookieKey:    []byte("dummy-cookie-key-r76-material"),
			},
			wantConfigured: true,
			wantAuthURL:    "https://oauth.example.invalid/auth",
			wantTokenURL:   "https://oauth.example.invalid/token",
			wantUserURL:    "https://oauth.example.invalid/userinfo",
			wantRevokeURL:  "https://oauth.example.invalid/revoke",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, err := NewGoogleOAuth(tc.cfg)
			if err != nil {
				t.Fatalf("NewGoogleOAuth: %v", err)
			}
			if got := g.Configured(); got != tc.wantConfigured {
				t.Fatalf("Configured() = %v, want %v", got, tc.wantConfigured)
			}
			if g.cfg.AuthURL != tc.wantAuthURL || g.cfg.TokenURL != tc.wantTokenURL ||
				g.cfg.UserInfoURL != tc.wantUserURL || g.cfg.RevokeURL != tc.wantRevokeURL {
				t.Fatalf("URLs = (%q, %q, %q, %q), want (%q, %q, %q, %q)",
					g.cfg.AuthURL, g.cfg.TokenURL, g.cfg.UserInfoURL, g.cfg.RevokeURL,
					tc.wantAuthURL, tc.wantTokenURL, tc.wantUserURL, tc.wantRevokeURL)
			}
			if g.cfg.CookieKey != nil {
				t.Fatal("expected CookieKey to be cleared on stored config")
			}
		})
	}

	var nilOAuth *GoogleOAuth
	if nilOAuth.Configured() {
		t.Fatal("nil GoogleOAuth.Configured() must be false")
	}
	// Distinct instances without CookieKey must generate independent keys.
	g1, err := NewGoogleOAuth(GoogleOAuthConfig{})
	if err != nil {
		t.Fatalf("NewGoogleOAuth g1: %v", err)
	}
	g2, err := NewGoogleOAuth(GoogleOAuthConfig{})
	if err != nil {
		t.Fatalf("NewGoogleOAuth g2: %v", err)
	}
	sealed, err := g1.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.invalid",
		AccessToken: "dummy-token-r76",
		ExpiresAt:   time.Now().UTC().Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	var out GoogleOAuthSession
	if err := g2.openJSONWithAAD(sealed, &out, oauthAADSession); err == nil {
		t.Fatal("expected independent random-key instance to reject ciphertext")
	}
}

func TestGoogleOAuthHardenR76IsValidEmailTable(t *testing.T) {
	exact254 := strings.Repeat("a", 254-len("@example.invalid")) + "@example.invalid"
	over255 := strings.Repeat("a", 255-len("@example.invalid")) + "@example.invalid"

	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"valid_basic", "host@example.invalid", true},
		{"valid_exact_254", exact254, true},
		{"invalid_len_255", over255, false},
		{"empty", "", false},
		{"at_only", "@", false},
		{"missing_domain", "host@", false},
		{"missing_local", "@example.invalid", false},
		{"double_at", "a@b@example.invalid", false},
		{"leading_space", " host@example.invalid", false},
		{"trailing_space", "host@example.invalid ", false},
		{"embedded_space", "ho st@example.invalid", false},
		{"control_nul", "host\x00@example.invalid", false},
		{"control_del", "host\x7f@example.invalid", false},
		{"format_zwsp", "host\u200b@example.invalid", false},
		{"invalid_utf8", "host\xff@example.invalid", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidOAuthEmail(tc.in); got != tc.want {
				t.Fatalf("isValidOAuthEmail(len=%d, %q) = %v, want %v", len(tc.in), tc.in, got, tc.want)
			}
		})
	}
}

func TestGoogleOAuthHardenR76ReadSessionBoundaries(t *testing.T) {
	base := time.Unix(1_770_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r76",
		ClientSecret: "dummy-secret-r76",
		CookieKey:    []byte("dummy-cookie-key-r76-material"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return base }

	sealSess := func(t *testing.T, sess GoogleOAuthSession, aad string) string {
		t.Helper()
		val, err := g.sealJSONWithAAD(sess, aad)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		return val
	}

	cases := []struct {
		name     string
		receiver *GoogleOAuth
		req      func(t *testing.T) *http.Request
		nowFn    func() time.Time
		wantOK   bool
	}{
		{
			name:     "nil_receiver",
			receiver: nil,
			req:      func(t *testing.T) *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) },
			wantOK:   false,
		},
		{
			name:     "nil_request",
			receiver: g,
			req:      func(t *testing.T) *http.Request { return nil },
			wantOK:   false,
		},
		{
			name:     "missing_cookie",
			receiver: g,
			req:      func(t *testing.T) *http.Request { return httptest.NewRequest(http.MethodGet, "/", nil) },
			wantOK:   false,
		},
		{
			name:     "whitespace_cookie",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "   "})
				return r
			},
			wantOK: false,
		},
		{
			name:     "oversized_cookie",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: strings.Repeat("a", maxOAuthCookieLen+1)})
				return r
			},
			wantOK: false,
		},
		{
			name:     "wrong_aad_state_cookie",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: "dummy-token-r76",
					ExpiresAt:   base.Unix() + 120,
				}, oauthAADState)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: false,
		},
		{
			name:     "empty_access_token",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: "   ",
					ExpiresAt:   base.Unix() + 120,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: false,
		},
		{
			name:     "access_token_exact_max_len",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: strings.Repeat("t", maxOAuthAccessTokenLen),
					ExpiresAt:   base.Unix() + 31,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: true,
		},
		{
			name:     "access_token_over_max_len",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: strings.Repeat("t", maxOAuthAccessTokenLen+1),
					ExpiresAt:   base.Unix() + 120,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: false,
		},
		{
			name:     "expires_at_exactly_now_plus_30_rejected",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: "dummy-token-r76",
					ExpiresAt:   base.Unix() + 30,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: false,
		},
		{
			name:     "expires_at_now_plus_31_accepted",
			receiver: g,
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: "dummy-token-r76",
					ExpiresAt:   base.Unix() + 31,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: true,
		},
		{
			name:     "unix_now_overflow_guard_rejects",
			receiver: g,
			nowFn:    func() time.Time { return time.Unix(math.MaxInt64-29, 0).UTC() },
			req: func(t *testing.T) *http.Request {
				val := sealSess(t, GoogleOAuthSession{
					Email:       "host@example.invalid",
					AccessToken: "dummy-token-r76",
					ExpiresAt:   math.MaxInt64,
				}, oauthAADSession)
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
				return r
			},
			wantOK: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recv := tc.receiver
			if tc.nowFn != nil {
				cloned := *recv
				cloned.now = tc.nowFn
				recv = &cloned
			}
			sess, ok := recv.ReadSession(tc.req(t))
			if ok != tc.wantOK {
				t.Fatalf("ReadSession() ok = %v, want %v (sess=%+v)", ok, tc.wantOK, sess)
			}
			if ok && sess == nil {
				t.Fatal("ReadSession() returned ok=true with nil session")
			}
		})
	}
}

func TestGoogleOAuthHardenR76ClearSessionNowTimeAndHelpers(t *testing.T) {
	// nowTime on nil receiver and zero-value GoogleOAuth.
	var nilOAuth *GoogleOAuth
	if nilOAuth.nowTime().IsZero() {
		t.Fatal("nilOAuth.nowTime() returned zero time")
	}
	zeroOAuth := &GoogleOAuth{}
	if zeroOAuth.nowTime().IsZero() {
		t.Fatal("zeroOAuth.nowTime() returned zero time")
	}
	fixed := time.Unix(1_770_000_123, 0).UTC()
	customOAuth := &GoogleOAuth{now: func() time.Time { return fixed }}
	if !customOAuth.nowTime().Equal(fixed) {
		t.Fatalf("customOAuth.nowTime() = %v, want %v", customOAuth.nowTime(), fixed)
	}

	// ClearSession table: nil writer, nil request (Secure=false), HTTPS request (Secure=true).
	customOAuth.ClearSession(nil, nil)

	clearCases := []struct {
		name       string
		req        *http.Request
		wantSecure bool
	}{
		{"nil_request", nil, false},
		{"plain_http", httptest.NewRequest(http.MethodGet, "http://host.example.invalid/", nil), false},
		{
			name: "tls_https",
			req: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "https://host.example.invalid/", nil)
				r.TLS = &tls.ConnectionState{}
				return r
			}(),
			wantSecure: true,
		},
	}
	for _, tc := range clearCases {
		t.Run("clear_"+tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			customOAuth.ClearSession(rec, tc.req)
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookie count = %d, want 1", len(cookies))
			}
			c := cookies[0]
			if c.Name != GoogleOAuthCookieName || c.Value != "" || c.MaxAge != -1 || c.Path != "/" ||
				!c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != tc.wantSecure {
				t.Fatalf("unexpected cleared cookie: %+v", c)
			}
		})
	}

	// randomURLToken invalid length boundaries.
	for _, n := range []int{0, -1, -32} {
		if _, err := randomURLToken(n); err == nil {
			t.Fatalf("randomURLToken(%d) expected error", n)
		}
	}

	// sanitizeOAuthError boundary lengths & character filter.
	errCases := []struct {
		in   string
		want string
	}{
		{"", "oauth_error"},
		{"access_denied", "access_denied"},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{strings.Repeat("a", 65), "oauth_error"},
		{"err with space", "oauth_error"},
		{"err<script>", "oauth_error"},
		{"a-b_c.1", "a-b_c.1"},
	}
	for _, tc := range errCases {
		if got := sanitizeOAuthError(tc.in); got != tc.want {
			t.Fatalf("sanitizeOAuthError(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizeReturnTo table.
	for _, tc := range []struct{ in, want string }{
		{"", "/"},
		{"/host", "/host"},
		{" /host ", "/host"},
		{"/host?x=1", "/"},
		{"//evil.example.invalid/host", "/"},
		{"/other", "/"},
	} {
		if got := sanitizeReturnTo(tc.in); got != tc.want {
			t.Fatalf("sanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// safeIAPError sentinel mapping.
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ErrIAPMissingHeader, ErrIAPMissingHeader.Error()},
		{ErrIAPUnauthorized, ErrIAPUnauthorized.Error()},
		{ErrIAPInvalidToken, ErrIAPInvalidToken.Error()},
		{ErrIAPUnknownKey, ErrIAPUnknownKey.Error()},
		{ErrIAPInvalidAudience, ErrIAPInvalidAudience.Error()},
		{ErrIAPInvalidProxyAuth, ErrIAPInvalidProxyAuth.Error()},
		{errors.New("internal details"), "IAP verification unavailable"},
	} {
		if got := safeIAPError(tc.err); got != tc.want {
			t.Fatalf("safeIAPError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}

	// sealJSON / openJSON on nil or zero-value GoogleOAuth fail closed.
	var dst map[string]any
	if _, err := nilOAuth.sealJSON(map[string]string{"k": "v"}); err == nil {
		t.Fatal("nilOAuth.sealJSON expected error")
	}
	if err := zeroOAuth.openJSON("abc", &dst); err == nil {
		t.Fatal("zeroOAuth.openJSON expected error")
	}
}

func TestGoogleOAuthHardenR76ConcurrentReadClearRace(t *testing.T) {
	base := time.Unix(1_770_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r76",
		ClientSecret: "dummy-secret-r76",
		CookieKey:    []byte("dummy-cookie-key-r76-race"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return base }

	validCookie, err := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.invalid",
		AccessToken: "dummy-token-r76",
		ExpiresAt:   base.Unix() + 300,
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	expiringCookie, err := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.invalid",
		AccessToken: "dummy-token-r76",
		ExpiresAt:   base.Unix() + 30,
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD expiring: %v", err)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				_ = g.Configured()
				_ = g.nowTime()

				reqOK := httptest.NewRequest(http.MethodGet, "https://host.example.invalid/", nil)
				reqOK.TLS = &tls.ConnectionState{}
				reqOK.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: validCookie})
				if _, ok := g.ReadSession(reqOK); !ok {
					t.Errorf("expected valid cookie to pass ReadSession")
				}

				reqExp := httptest.NewRequest(http.MethodGet, "https://host.example.invalid/", nil)
				reqExp.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: expiringCookie})
				if _, ok := g.ReadSession(reqExp); ok {
					t.Errorf("expected expiring boundary cookie to fail ReadSession")
				}

				rec := httptest.NewRecorder()
				g.ClearSession(rec, reqOK)
			}
		}()
	}
	wg.Wait()
}
