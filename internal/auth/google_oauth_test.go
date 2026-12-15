package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.FormValue("code") != "auth-code-123" || r.FormValue("client_id") != "cid" {
				http.Error(w, "bad token req", http.StatusBadRequest)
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
			_ = json.NewEncoder(w).Encode(map[string]string{
				"email": "Host@example.com",
			})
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

	// Disconnect clears cookie.
	discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discRec := httptest.NewRecorder()
	goAuth.HandleDisconnect().ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d", discRec.Code)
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
