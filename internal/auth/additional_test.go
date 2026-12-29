package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestNewSignerEphemeralSecret(t *testing.T) {
	s, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\") failed: %v", err)
	}
	tok := s.SignHost("ROOM1")
	if role, _, ok := s.Verify(tok, "ROOM1"); !ok || role != RoleHost {
		t.Fatal("expected ephemeral signer token to verify successfully")
	}
}

func TestSetHostAndPlayerCookies(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/", nil)
	rec := httptest.NewRecorder()
	SetHostCookie(rec, req, "host-token-123")
	SetPlayerCookie(rec, req, "player-token-456")

	res := rec.Result()
	cookies := res.Cookies()
	if len(cookies) != 2 {
		t.Fatalf("expected 2 cookies, got %d", len(cookies))
	}
	foundHost, foundPlayer := false, false
	for _, c := range cookies {
		if c.Name == HostCookieName && c.Value == "host-token-123" && c.HttpOnly && c.Secure {
			foundHost = true
		}
		if c.Name == PlayerCookieName && c.Value == "player-token-456" && c.HttpOnly && c.Secure {
			foundPlayer = true
		}
	}
	if !foundHost || !foundPlayer {
		t.Fatalf("cookies not set correctly: %+v", cookies)
	}
}

func TestSealOpenJSONWithoutAAD(t *testing.T) {
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		CookieKey:    []byte("test-key-32-bytes-long-padding-ok"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	type TestPayload struct {
		Val string `json:"val"`
	}

	sealed, err := goAuth.sealJSON(TestPayload{Val: "hello"})
	if err != nil {
		t.Fatalf("sealJSON: %v", err)
	}

	var got TestPayload
	if err := goAuth.openJSON(sealed, &got); err != nil {
		t.Fatalf("openJSON: %v", err)
	}
	if got.Val != "hello" {
		t.Fatalf("got %q, want hello", got.Val)
	}

	// Tampered ciphertext or invalid base64 should fail.
	if err := goAuth.openJSON("not-base64-or-too-short", &got); err == nil {
		t.Fatal("expected error opening malformed JSON ciphertext")
	}
}

func TestSanitizeOAuthError(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"access_denied", "access_denied"},
		{"<script>alert(1)</script>", "oauth_error"},
		{"", "oauth_error"},
		{string(make([]byte, 200)), "oauth_error"},
	}
	for _, tc := range cases {
		if got := sanitizeOAuthError(tc.in); got != tc.want {
			t.Fatalf("sanitizeOAuthError(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestGoogleOAuthErrorPaths(t *testing.T) {
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token_fail":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		case "/userinfo_fail":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      oauthSrv.URL + "/auth",
		TokenURL:     oauthSrv.URL + "/token_fail",
		UserInfoURL:  oauthSrv.URL + "/userinfo_fail",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    []byte("test-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// Test token exchange failure redirect
	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start", nil)
	startRec := httptest.NewRecorder()
	goAuth.HandleStart(nil).ServeHTTP(startRec, startReq)
	loc, _ := url.Parse(startRec.Header().Get("Location"))
	stateVal := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}

	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(stateVal)+"&code=bad", nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if got := cbRec.Header().Get("Location"); got != "/?oauth_error=token_exchange_failed" {
		t.Fatalf("token exchange fail redirect = %q, want /?oauth_error=token_exchange_failed", got)
	}
}
