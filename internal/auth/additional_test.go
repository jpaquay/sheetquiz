package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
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

func TestSafeIAPErrorAllBranches(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{ErrIAPMissingHeader, ErrIAPMissingHeader.Error()},
		{ErrIAPUnauthorized, ErrIAPUnauthorized.Error()},
		{ErrIAPInvalidToken, ErrIAPInvalidToken.Error()},
		{ErrIAPUnknownKey, ErrIAPUnknownKey.Error()},
		{ErrIAPInvalidAudience, ErrIAPInvalidAudience.Error()},
		{ErrIAPInvalidProxyAuth, ErrIAPInvalidProxyAuth.Error()},
		{http.ErrAbortHandler, "IAP verification unavailable"},
	}
	for _, tc := range cases {
		if got := safeIAPError(tc.err); got != tc.want {
			t.Fatalf("safeIAPError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestGoogleOAuthRedirectURLAndHelpers(t *testing.T) {
	// Explicit RedirectURL takes precedence.
	gExplicit, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		RedirectURL:  "https://explicit.example.com/cb",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "http://ignored.example.com/start", nil)
	if got := gExplicit.redirectURL(req); got != "https://explicit.example.com/cb" {
		t.Fatalf("explicit redirectURL = %q", got)
	}

	// PublicBaseURL trims trailing slash.
	gBase, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:      "cid",
		ClientSecret:  "csec",
		PublicBaseURL: "https://public.example.com///",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	if got := gBase.redirectURL(req); got != "https://public.example.com/api/oauth/google/callback" {
		t.Fatalf("public base redirectURL = %q", got)
	}

	// Trusted proxy honors X-Forwarded-Host and X-Forwarded-Proto.
	gDerived, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	proxied := httptest.NewRequest(http.MethodGet, "http://internal.local/start", nil)
	proxied.RemoteAddr = "10.0.0.5:1234"
	proxied.Header.Set("X-Forwarded-Proto", "https, http")
	proxied.Header.Set("X-Forwarded-Host", "quiz.example.com, proxy.internal")
	if got := gDerived.redirectURL(proxied); got != "https://quiz.example.com/api/oauth/google/callback" {
		t.Fatalf("proxied redirectURL = %q", got)
	}

	// Untrusted proxy ignores X-Forwarded-Host and X-Forwarded-Proto.
	untrusted := httptest.NewRequest(http.MethodGet, "http://app.example.com/start", nil)
	untrusted.RemoteAddr = "203.0.113.10:5555"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-Host", "evil.example.com")
	if got := gDerived.redirectURL(untrusted); got != "http://app.example.com/api/oauth/google/callback" {
		t.Fatalf("untrusted redirectURL = %q", got)
	}

	// Malformed Host falls back to localhost.
	badHost := httptest.NewRequest(http.MethodGet, "http://localhost/start", nil)
	badHost.Host = "bad host\r\n"
	if got := gDerived.redirectURL(badHost); got != "http://localhost/api/oauth/google/callback" {
		t.Fatalf("bad host redirectURL = %q", got)
	}

	// sanitizeHostHeader rejects control chars, oversized, and invalid URLs.
	for _, bad := range []string{"", "a/b", "host\x00", "[::1", string(make([]byte, 260))} {
		if got := sanitizeHostHeader(bad); got != "" {
			t.Fatalf("sanitizeHostHeader(%q) = %q, want empty", bad, got)
		}
	}

	// constantTimeEqualFold edge cases.
	if constantTimeEqualFold("", "") || constantTimeEqualFold("a@b.com", "") {
		t.Fatal("constantTimeEqualFold should return false for empty input")
	}
	if !constantTimeEqualFold(" Admin@Example.COM ", "admin@example.com") {
		t.Fatal("constantTimeEqualFold should match case-insensitively")
	}
	if constantTimeEqualFold("a@b.com", "a@c.com") {
		t.Fatal("constantTimeEqualFold should reject mismatch")
	}
}

func TestGoogleOAuthUnconfiguredAndCallbackEdgeCases(t *testing.T) {
	unconfigured, err := NewGoogleOAuth(GoogleOAuthConfig{})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	startRec := httptest.NewRecorder()
	unconfigured.HandleStart(nil).ServeHTTP(startRec, httptest.NewRequest(http.MethodGet, "/start", nil))
	if startRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured HandleStart status = %d, want 503", startRec.Code)
	}
	cbRec := httptest.NewRecorder()
	unconfigured.HandleCallback(nil).ServeHTTP(cbRec, httptest.NewRequest(http.MethodGet, "/cb", nil))
	if cbRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured HandleCallback status = %d, want 503", cbRec.Code)
	}

	// Invalid AuthURL on HandleStart.
	badAuthURL, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      "://bad",
		CookieKey:    []byte("key-material-for-bad-auth-url-test"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	rec := httptest.NewRecorder()
	badAuthURL.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/start", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("invalid AuthURL HandleStart status = %d, want 500", rec.Code)
	}

	// ReadSession edge cases.
	if _, ok := badAuthURL.ReadSession(httptest.NewRequest(http.MethodGet, "/", nil)); ok {
		t.Fatal("expected ReadSession false without cookie")
	}
	emptyReq := httptest.NewRequest(http.MethodGet, "/", nil)
	emptyReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "   "})
	if _, ok := badAuthURL.ReadSession(emptyReq); ok {
		t.Fatal("expected ReadSession false for blank cookie")
	}
	badCookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badCookieReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "tampered"})
	if _, ok := badAuthURL.ReadSession(badCookieReq); ok {
		t.Fatal("expected ReadSession false for tampered cookie")
	}
	expiredSess, err := badAuthURL.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "user@example.com",
		AccessToken: "tok",
		ExpiresAt:   badAuthURL.now().UTC().Unix() + 10,
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	expiredReq := httptest.NewRequest(http.MethodGet, "/", nil)
	expiredReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: expiredSess})
	if _, ok := badAuthURL.ReadSession(expiredReq); ok {
		t.Fatal("expected ReadSession false for near-expired session")
	}

	// Callback branches: missing state cookie, empty fields in sealed state, error param, missing code.
	cbMissing := httptest.NewRecorder()
	badAuthURL.HandleCallback(nil).ServeHTTP(cbMissing, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/cb", nil))
	if got := cbMissing.Header().Get("Location"); got != "/?oauth_error=missing_state" {
		t.Fatalf("missing state redirect = %q", got)
	}

	emptyState, _ := badAuthURL.sealJSONWithAAD(oauthStatePayload{
		ReturnTo:  "/host",
		ExpiresAt: badAuthURL.now().UTC().Add(time.Minute).Unix(),
	}, oauthAADState)
	reqEmptyState := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/cb", nil)
	reqEmptyState.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: emptyState})
	recEmptyState := httptest.NewRecorder()
	badAuthURL.HandleCallback(nil).ServeHTTP(recEmptyState, reqEmptyState)
	if got := recEmptyState.Header().Get("Location"); got != "/host?oauth_error=invalid_state" {
		t.Fatalf("empty state fields redirect = %q", got)
	}

	// Valid state with error param and missing code.
	validState, _ := badAuthURL.sealJSONWithAAD(oauthStatePayload{
		State:        "st123",
		CodeVerifier: "ver123",
		ReturnTo:     "/host",
		ExpiresAt:    badAuthURL.now().UTC().Add(time.Minute).Unix(),
	}, oauthAADState)
	reqErr := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/cb?state=st123&error=bad!val", nil)
	reqErr.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: validState})
	recErr := httptest.NewRecorder()
	badAuthURL.HandleCallback(nil).ServeHTTP(recErr, reqErr)
	if got := recErr.Header().Get("Location"); got != "/host?oauth_error=oauth_error" {
		t.Fatalf("error param redirect = %q", got)
	}

	reqNoCode := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/cb?state=st123", nil)
	reqNoCode.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: validState})
	recNoCode := httptest.NewRecorder()
	badAuthURL.HandleCallback(nil).ServeHTTP(recNoCode, reqNoCode)
	if got := recNoCode.Header().Get("Location"); got != "/host?oauth_error=missing_code" {
		t.Fatalf("missing code redirect = %q", got)
	}
}

func TestGoogleOAuthRevokeExchangeUserInfoAndTTLClamping(t *testing.T) {
	var tokenExpiresIn int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token_empty":
			_, _ = w.Write([]byte(`{"access_token":"","expires_in":3600}`))
		case "/token_bad_json":
			_, _ = w.Write([]byte(`{not-json`))
		case "/token_ok":
			_, _ = w.Write([]byte(`{"access_token":"tok-ok","expires_in":` + strconv.Itoa(tokenExpiresIn) + `}`))
		case "/userinfo_ok":
			_, _ = w.Write([]byte(`{"email":"  Host@Example.com ","email_verified":true}`))
		case "/userinfo_bad_json":
			_, _ = w.Write([]byte(`{not-json`))
		case "/userinfo_unverified":
			_, _ = w.Write([]byte(`{"email":"u@example.com","email_verified":false}`))
		case "/revoke_fail":
			w.WriteHeader(http.StatusBadRequest)
		case "/revoke_ok":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		TokenURL:     srv.URL + "/token_empty",
		UserInfoURL:  srv.URL + "/userinfo_bad_json",
		RevokeURL:    srv.URL + "/revoke_fail",
		CookieKey:    []byte("test-cookie-key-32-bytes-minimum"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	if err := g.revokeToken(context.Background(), ""); err != nil {
		t.Fatalf("revoke empty token should be nil, got %v", err)
	}
	if err := g.revokeToken(context.Background(), "tok"); err == nil {
		t.Fatal("expected revokeToken error on 400")
	}
	g.cfg.RevokeURL = srv.URL + "/revoke_ok"
	if err := g.revokeToken(context.Background(), "tok"); err != nil {
		t.Fatalf("revokeToken 200 failed: %v", err)
	}

	if _, err := g.exchangeCode(context.Background(), "c", "r", "v"); err == nil {
		t.Fatal("expected exchangeCode error on empty access_token")
	}
	g.cfg.TokenURL = srv.URL + "/token_bad_json"
	if _, err := g.exchangeCode(context.Background(), "c", "r", "v"); err == nil {
		t.Fatal("expected exchangeCode error on malformed JSON")
	}

	if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil {
		t.Fatal("expected fetchUserEmail error on malformed JSON")
	}
	g.cfg.UserInfoURL = srv.URL + "/userinfo_unverified"
	if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil {
		t.Fatal("expected fetchUserEmail error on unverified email")
	}

	// TTL clamping branches via HandleCallback (<=60 -> 3600, >maxOAuthSessionTTL -> maxOAuthSessionTTL).
	g.cfg.TokenURL = srv.URL + "/token_ok"
	g.cfg.UserInfoURL = srv.URL + "/userinfo_ok"
	for _, tc := range []struct {
		expiresIn int
		wantMax   int
	}{
		{30, 3600},
		{maxOAuthSessionTTL + 500, maxOAuthSessionTTL},
	} {
		tokenExpiresIn = tc.expiresIn
		st, _ := g.sealJSONWithAAD(oauthStatePayload{
			State:        "st",
			CodeVerifier: "ver",
			ReturnTo:     "/",
			ExpiresAt:    g.now().UTC().Add(time.Minute).Unix(),
		}, oauthAADState)
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/cb?state=st&code=ok", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: st})
		rec := httptest.NewRecorder()
		g.HandleCallback(nil).ServeHTTP(rec, req)
		if got := rec.Header().Get("Location"); got != "/?oauth=connected" {
			t.Fatalf("expiresIn=%d redirect=%q, want /?oauth=connected", tc.expiresIn, got)
		}
		var sessCookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				sessCookie = c
			}
		}
		if sessCookie == nil || sessCookie.MaxAge != tc.wantMax {
			t.Fatalf("expiresIn=%d cookie=%+v, want MaxAge=%d", tc.expiresIn, sessCookie, tc.wantMax)
		}
	}

	// HandleStart with IAP required and missing assertion returns 401.
	iapV := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud",
		AdminEmails: ParseAdminEmails("admin@example.com"),
	})
	rec := httptest.NewRecorder()
	g.HandleStart(iapV).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/start", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("HandleStart IAP missing status = %d, want 401", rec.Code)
	}
}

func TestSessionAndProxyAssertionEdgeCases(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	if got := SignProxyAssertion(nil, "jwt", now); got != "" {
		t.Fatalf("SignProxyAssertion empty secret = %q", got)
	}
	if VerifyProxyAssertion(nil, "jwt", "1.aa", now) {
		t.Fatal("VerifyProxyAssertion should fail with empty secret")
	}
	secret := []byte("proxy-secret")
	for _, bad := range []string{"", "no-dot", "1.2.3", "abc.def", "0.aa", "-5.aa"} {
		if VerifyProxyAssertion(secret, "jwt", bad, now) {
			t.Fatalf("VerifyProxyAssertion unexpectedly accepted %q", bad)
		}
	}
	valid := SignProxyAssertion(secret, "jwt", now)
	if !VerifyProxyAssertion(secret, "jwt", valid, now.Add(30*time.Second)) {
		t.Fatal("VerifyProxyAssertion should accept within 60s skew")
	}
	if VerifyProxyAssertion(secret, "jwt", valid, now.Add(61*time.Second)) {
		t.Fatal("VerifyProxyAssertion should reject >60s skew")
	}
	if VerifyProxyAssertion(secret, "jwt", strconv.FormatInt(now.Unix(), 10)+".zzzz", now) {
		t.Fatal("VerifyProxyAssertion should reject invalid hex")
	}
	if VerifyProxyAssertion(secret, "jwt", strconv.FormatInt(now.Unix(), 10)+".abcd", now) {
		t.Fatal("VerifyProxyAssertion should reject short MAC")
	}

	s, err := NewSigner("session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return now }
	if got := s.SignHostWithTTL("bad|room", 0); got != "" {
		t.Fatalf("SignHostWithTTL invalid room = %q", got)
	}
	if got := s.SignPlayerWithTTL("ROOM1", "", 0); got != "" {
		t.Fatalf("SignPlayerWithTTL empty player = %q", got)
	}
	hTok := s.SignHostWithTTL("ROOM1", 0)
	if role, _, ok := s.VerifyAt(hTok, "ROOM1", now.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
		t.Fatal("expected default TTL host token to verify")
	}
	pTok := s.SignPlayerWithTTL("ROOM1", "p1", 0)
	if role, pid, ok := s.VerifyAt(pTok, "ROOM1", now.Add(DefaultSessionTTL-time.Second)); !ok || role != RolePlayer || pid != "p1" {
		t.Fatal("expected default TTL player token to verify")
	}
	if _, _, ok := s.VerifyAt("x|ROOM1|123", "ROOM1", now); ok {
		t.Fatal("expected unknown role prefix to fail VerifyAt")
	}
	if _, _, ok := s.VerifyAt("", "ROOM1", now); ok {
		t.Fatal("expected empty token to fail VerifyAt")
	}

	if IsHTTPS(nil) {
		t.Fatal("IsHTTPS(nil) should be false")
	}
	if IsTrustedProxyAddr("not-an-ip") {
		t.Fatal("IsTrustedProxyAddr should reject invalid IP")
	}
	if !IsTrustedProxyAddr("100.64.0.10") {
		t.Fatal("IsTrustedProxyAddr should trust bare CGNAT IP")
	}
	if IsTrustedProxyAddr("8.8.8.8:443") {
		t.Fatal("IsTrustedProxyAddr should reject public IP")
	}
}

func TestIAPFetchAndVerifyTokenEdgeCases(t *testing.T) {
	mode := "status500"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "status500":
			w.WriteHeader(http.StatusInternalServerError)
		case "bad_json":
			_, _ = w.Write([]byte(`{not-json`))
		case "no_valid_keys":
			_, _ = w.Write([]byte(`{"keys":[{"kid":"k1","kty":"RSA"},{"kid":"k2","kty":"EC","crv":"P-256","x":"!!!","y":"!!!"},{"kid":"k3","kty":"EC","crv":"P-256","x":"AQ","y":"AQ"}]}`))
		}
	}))
	defer srv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      srv.URL,
	})
	for _, m := range []string{"status500", "bad_json", "no_valid_keys"} {
		mode = m
		if err := v.fetchAndStoreKeys(context.Background()); err == nil {
			t.Fatalf("fetchAndStoreKeys(%s) expected error", m)
		}
	}

	// Token format error branches before key lookup.
	now := time.Now().UTC()
	for _, bad := range []string{"", "only.two", "!!!.bbb.ccc", string(make([]byte, maxIAPTokenLen+1))} {
		if _, err := v.VerifyToken(context.Background(), bad, now); err == nil {
			t.Fatalf("VerifyToken unexpectedly accepted malformed token len=%d", len(bad))
		}
	}

	// Refresh with canceled context returns ctx.Err().
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.refreshKeys(ctx); err == nil {
		t.Fatal("expected refreshKeys error on canceled context")
	}
}
