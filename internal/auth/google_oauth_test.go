package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoogleOAuthFullFlowWithIAP(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{
					"kid": "k1",
					"kty": "EC",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(xBytes),
					"y":   base64.RawURLEncoding.EncodeToString(yBytes),
				},
			},
		})
	}))
	defer jwkSrv.Close()

	var gotCodeVerifier string
	var revokedToken atomic.Value
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.FormValue("code") != "auth-code-123" || r.FormValue("client_id") != "cid" {
				http.Error(w, "bad token req", http.StatusBadRequest)
				return
			}
			gotCodeVerifier = r.FormValue("code_verifier")
			if gotCodeVerifier == "" {
				http.Error(w, "missing code_verifier", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "test-oauth-access-token",
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer test-oauth-access-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "Host@example.com",
				"email_verified": true,
			})
		case "/revoke":
			_ = r.ParseForm()
			revokedToken.Store(r.FormValue("token"))
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/123456789012/global/backendServices/1",
		AdminEmails: ParseAdminEmails("host@example.com"),
		JWKURL:      jwkSrv.URL,
	})

	signer, err := NewSigner("test-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      oauthSrv.URL + "/auth",
		TokenURL:     oauthSrv.URL + "/token",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// Unauthenticated start must fail with 401 when IAP is required.
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	unauthRec := httptest.NewRecorder()
	goAuth.HandleStart(iap).ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth start status = %d, want 401", unauthRec.Code)
	}

	now := time.Now().UTC()
	validJWT := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/123456789012/global/backendServices/1",
		"sub":   "accounts.google.com:123",
		"email": "host@example.com",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})

	// Authorized start redirects to Google with login_hint and sets encrypted state cookie.
	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
	startReq.Header.Set(IAPAssertionHeader, validJWT)
	startReq.Header.Set("X-Forwarded-Proto", "https")
	startRec := httptest.NewRecorder()
	goAuth.HandleStart(iap).ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusFound {
		t.Fatalf("start status = %d, want 302", startRec.Code)
	}
	loc, err := url.Parse(startRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if loc.Query().Get("login_hint") != "host@example.com" {
		t.Fatalf("expected login_hint=host@example.com, got %q", loc.Query().Get("login_hint"))
	}
	if !strings.Contains(loc.Query().Get("scope"), "spreadsheets.readonly") {
		t.Fatalf("missing spreadsheets.readonly scope: %s", loc.RawQuery)
	}
	if loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("expected code_challenge_method=S256, got %q", loc.Query().Get("code_challenge_method"))
	}
	codeChallenge := loc.Query().Get("code_challenge")
	if codeChallenge == "" {
		t.Fatal("missing PKCE code_challenge")
	}
	stateVal := loc.Query().Get("state")

	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing oauth state cookie")
	}

	// CSRF mismatch must be rejected cleanly.
	badCbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state=wrong&code=auth-code-123", nil)
	badCbReq.Header.Set(IAPAssertionHeader, validJWT)
	badCbReq.AddCookie(stateCookie)
	badCbRec := httptest.NewRecorder()
	goAuth.HandleCallback(iap).ServeHTTP(badCbRec, badCbReq)
	if !strings.Contains(badCbRec.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("expected state_mismatch redirect, got %q", badCbRec.Header().Get("Location"))
	}

	// Valid callback exchanges code and sets encrypted sq_google_oauth cookie.
	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(stateVal)+"&code=auth-code-123", nil)
	cbReq.Header.Set(IAPAssertionHeader, validJWT)
	cbReq.Header.Set("X-Forwarded-Proto", "https")
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	goAuth.HandleCallback(iap).ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/host?oauth=connected" {
		t.Fatalf("unexpected callback redirect: code=%d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	// Verify PKCE S256 challenge matches the code_verifier sent to the token endpoint.
	verSum := sha256.Sum256([]byte(gotCodeVerifier))
	if wantChallenge := base64.RawURLEncoding.EncodeToString(verSum[:]); wantChallenge != codeChallenge {
		t.Fatalf("PKCE challenge mismatch: sha256(verifier)=%q, sent challenge=%q", wantChallenge, codeChallenge)
	}

	var oauthCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			oauthCookie = c
		}
	}
	if oauthCookie == nil || strings.Contains(oauthCookie.Value, "test-oauth-access-token") {
		t.Fatalf("expected encrypted oauth cookie, got %+v", oauthCookie)
	}

	readReq := httptest.NewRequest(http.MethodGet, "/", nil)
	readReq.AddCookie(oauthCookie)
	sess, ok := goAuth.ReadSession(readReq)
	if !ok || sess.Email != "host@example.com" || sess.AccessToken != "test-oauth-access-token" {
		t.Fatalf("ReadSession mismatch: ok=%v sess=%+v", ok, sess)
	}

	// Disconnect revokes token at Google and clears cookie.
	discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discReq.AddCookie(oauthCookie)
	discRec := httptest.NewRecorder()
	goAuth.HandleDisconnect().ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d", discRec.Code)
	}
	if got, _ := revokedToken.Load().(string); got != "test-oauth-access-token" {
		t.Fatalf("expected disconnect to revoke token, got %q", got)
	}
	var cleared bool
	for _, c := range discRec.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("expected disconnect to clear sq_google_oauth cookie")
	}

	// Security audit: open-redirect return_to payloads must sanitize strictly to "/",
	// and cookies behind X-Forwarded-Proto: https must carry HttpOnly, Secure, SameSite=Lax.
	for _, evil := range []string{"//evil.com", "https://evil.com/steal", "/host/extra", "/\\evil.com"} {
		if got := sanitizeReturnTo(evil); got != "/" {
			t.Fatalf("sanitizeReturnTo(%q) = %q, want /", evil, got)
		}
	}
	if got := sanitizeReturnTo(" /host "); got != "/host" {
		t.Fatalf("sanitizeReturnTo(/host) = %q, want /host", got)
	}
	if !stateCookie.HttpOnly || !stateCookie.Secure || stateCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("state cookie flags insecure: %+v", stateCookie)
	}
	if !oauthCookie.HttpOnly || !oauthCookie.Secure || oauthCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("oauth cookie flags insecure: %+v", oauthCookie)
	}
}

func TestGoogleOAuthStateExpiryAndUnverifiedEmail(t *testing.T) {
	var emailVerified atomic.Bool
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-123",
				"expires_in":   3600,
			})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "unverified@example.com",
				"email_verified": emailVerified.Load(),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      oauthSrv.URL + "/auth",
		TokenURL:     oauthSrv.URL + "/token",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    []byte("test-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	goAuth.now = func() time.Time { return curTime }

	// Start flow to obtain state cookie.
	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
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
	if stateCookie == nil {
		t.Fatal("missing state cookie")
	}

	// 1. Unverified email must be rejected with oauth_error=userinfo_failed.
	emailVerified.Store(false)
	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(stateVal)+"&code=abc", nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if got := cbRec.Header().Get("Location"); got != "/host?oauth_error=userinfo_failed" {
		t.Fatalf("unverified email redirect = %q, want /host?oauth_error=userinfo_failed", got)
	}

	// 2. Expired state cookie (>10m) must be rejected server-side with oauth_error=state_expired.
	emailVerified.Store(true)
	curTime = curTime.Add(oauthStateTTL + time.Second)
	expReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(stateVal)+"&code=abc", nil)
	expReq.AddCookie(stateCookie)
	expRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(expRec, expReq)
	if got := expRec.Header().Get("Location"); got != "/host?oauth_error=state_expired" {
		t.Fatalf("expired state redirect = %q, want /host?oauth_error=state_expired", got)
	}
}

func TestGoogleOAuthAADDomainSeparationAndErrorSanitization(t *testing.T) {
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		CookieKey:    []byte("test-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start", nil)
	startRec := httptest.NewRecorder()
	goAuth.HandleStart(nil).ServeHTTP(startRec, startReq)
	loc, _ := url.Parse(startRec.Header().Get("Location"))
	if loc.Query().Get("nonce") == "" {
		t.Fatal("expected OIDC nonce parameter in auth URL")
	}
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing state cookie")
	}

	// State ciphertext must not decrypt as an OAuth session cookie due to AAD domain separation.
	readReq := httptest.NewRequest(http.MethodGet, "/", nil)
	readReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: stateCookie.Value})
	if _, ok := goAuth.ReadSession(readReq); ok {
		t.Fatal("state ciphertext must not be accepted as session ciphertext")
	}

	// Untrusted error query parameter is sanitized before redirect.
	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?error="+url.QueryEscape("access_denied <script>alert(1)</script>"), nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if got := cbRec.Header().Get("Location"); strings.Contains(got, "script") || strings.Contains(got, "%3C") {
		t.Fatalf("unsanitized error reflected in redirect: %q", got)
	}
	if got := cbRec.Header().Get("Location"); got != "/?oauth_error=state_mismatch" {
		t.Fatalf("error callback without matching state = %q, want /?oauth_error=state_mismatch", got)
	}
	if cc := startRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("start Cache-Control = %q, want no-store", cc)
	}
	if cc := cbRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("callback Cache-Control = %q, want no-store", cc)
	}
}

func TestGoogleOAuthHardeningBoundsAndFailClosed(t *testing.T) {
	// 1. Token endpoint redirect must not be followed, and huge expires_in must be clamped safely.
	var redirected atomic.Bool
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token-redirect":
			http.Redirect(w, r, "/token-target", http.StatusTemporaryRedirect)
		case "/token-target":
			redirected.Store(true)
			w.WriteHeader(http.StatusOK)
		case "/token-huge-ttl":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-huge",
				"expires_in":   1 << 40,
			})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.com",
				"email_verified": true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	goAuthRedir, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		TokenURL:     oauthSrv.URL + "/token-redirect",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		CookieKey:    []byte("test-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth redirect: %v", err)
	}
	if _, err := goAuthRedir.exchangeCode(t.Context(), "c", "https://quiz.example.com/cb", "v"); err == nil {
		t.Fatal("expected redirect from token endpoint to be rejected")
	}
	if redirected.Load() {
		t.Fatal("OAuth HTTP client must not follow redirects")
	}

	// 2. Huge expires_in clamps to maxOAuthSessionTTL instead of overflowing time.Duration.
	cur := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		TokenURL:     oauthSrv.URL + "/token-huge-ttl",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		CookieKey:    []byte("test-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	goAuth.now = func() time.Time { return cur }

	stateVal := "valid-state"
	sealedState, err := goAuth.sealJSONWithAAD(oauthStatePayload{
		State:        stateVal,
		CodeVerifier: "verifier",
		ReturnTo:     "/host",
		ExpiresAt:    cur.Add(time.Minute).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+stateVal+"&code=ok", nil)
	cbReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
	cbRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if got := cbRec.Header().Get("Location"); got != "/host?oauth=connected" {
		t.Fatalf("huge TTL callback redirect = %q, want /host?oauth=connected", got)
	}
	var oauthCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			oauthCookie = c
		}
	}
	if oauthCookie == nil || oauthCookie.MaxAge != maxOAuthSessionTTL {
		t.Fatalf("expected oauth cookie MaxAge=%d, got %+v", maxOAuthSessionTTL, oauthCookie)
	}

	// 3. ReadSession rejects empty email even if ciphertext is valid.
	noEmailVal, _ := goAuth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       " ",
		AccessToken: "tok",
		ExpiresAt:   cur.Add(time.Hour).Unix(),
	}, oauthAADSession)
	noEmailReq := httptest.NewRequest(http.MethodGet, "/", nil)
	noEmailReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: noEmailVal})
	if _, ok := goAuth.ReadSession(noEmailReq); ok {
		t.Fatal("ReadSession must reject session with empty email")
	}

	// 4. IAP-protected callback rejects state missing ExpectedEmail (fail closed).
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("host@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	iap.now = func() time.Time { return cur }
	validJWT := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "host@example.com",
		"iat":   cur.Unix() - 5,
		"exp":   cur.Unix() + 300,
	})
	iapCbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+stateVal+"&code=ok", nil)
	iapCbReq.Header.Set(IAPAssertionHeader, validJWT)
	iapCbReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
	iapCbRec := httptest.NewRecorder()
	goAuth.HandleCallback(iap).ServeHTTP(iapCbRec, iapCbReq)
	if got := iapCbRec.Header().Get("Location"); got != "/host?oauth_error=unauthorized_email" {
		t.Fatalf("missing ExpectedEmail under IAP redirect = %q, want /host?oauth_error=unauthorized_email", got)
	}

	// 5. sanitizeHostHeader enforces length and control-char bounds; safeIAPError hides non-sentinel errors.
	if got := sanitizeHostHeader(strings.Repeat("a", 254) + ".com"); got != "" {
		t.Fatalf("expected oversized host to be rejected, got %q", got)
	}
	if got := sanitizeHostHeader("quiz.example.com\x01"); got != "" {
		t.Fatalf("expected control char host to be rejected, got %q", got)
	}
	if got := safeIAPError(url.InvalidHostError("internal.secret.local")); got != "IAP verification unavailable" {
		t.Fatalf("safeIAPError leaked internal error: %q", got)
	}
}
