package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r280RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r280RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r280NewECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	return k
}

func r280JWKEntry(kid, use, alg string, pub *ecdsa.PublicKey) map[string]any {
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)
	return map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": use,
		"alg": alg,
		"x":   base64.RawURLEncoding.EncodeToString(xBytes),
		"y":   base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

func r280SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(unsigned))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r280Resp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestAuthHardenR280GoogleOAuthHandleStartAndCallbackEdges(t *testing.T) {
	// Nil receiver safety.
	var nilOAuth *GoogleOAuth
	if nilOAuth.Configured() {
		t.Fatal("nil GoogleOAuth must not be configured")
	}
	if _, err := nilOAuth.sealJSONWithAAD(map[string]string{"a": "b"}, oauthAADState); err == nil {
		t.Fatal("expected error sealing with nil GoogleOAuth")
	}
	recNilDisc := httptest.NewRecorder()
	nilOAuth.HandleDisconnect()(recNilDisc, httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil))
	if recNilDisc.Code != http.StatusOK || !strings.Contains(recNilDisc.Body.String(), `"connected":false`) {
		t.Fatalf("nil HandleDisconnect status=%d body=%s", recNilDisc.Code, recNilDisc.Body.String())
	}

	// randomURLToken invalid length and sealJSONWithAAD unmarshalable value.
	if _, err := randomURLToken(0); err == nil {
		t.Fatal("expected error for randomURLToken(0)")
	}
	if _, err := randomURLToken(-3); err == nil {
		t.Fatal("expected error for randomURLToken(-3)")
	}

	// Empty URLs apply defaults and empty CookieKey generates ephemeral working key.
	defOAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r280",
		ClientSecret: "secret-r280",
		AuthURL:      "   ",
		TokenURL:     "   ",
		UserInfoURL:  "   ",
		RevokeURL:    "   ",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth defaults: %v", err)
	}
	if defOAuth.cfg.AuthURL != DefaultGoogleAuthURL ||
		defOAuth.cfg.TokenURL != DefaultGoogleTokenURL ||
		defOAuth.cfg.UserInfoURL != DefaultGoogleUserURL ||
		defOAuth.cfg.RevokeURL != DefaultGoogleRevokeURL {
		t.Fatalf("expected default Google OAuth endpoints, got %+v", defOAuth.cfg)
	}
	if _, err := defOAuth.sealJSONWithAAD(make(chan int), oauthAADState); err == nil {
		t.Fatal("expected marshal error from sealJSONWithAAD")
	}

	// Unconfigured HandleStart / HandleCallback -> 503.
	unconf, err := NewGoogleOAuth(GoogleOAuthConfig{ClientID: "only-id"})
	if err != nil {
		t.Fatalf("NewGoogleOAuth unconf: %v", err)
	}
	rec := httptest.NewRecorder()
	unconf.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/start", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured HandleStart status=%d, want 503", rec.Code)
	}
	rec = httptest.NewRecorder()
	unconf.HandleCallback(nil)(rec, httptest.NewRequest(http.MethodGet, "/cb", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured HandleCallback status=%d, want 503", rec.Code)
	}

	// Invalid AuthURL cases -> 500.
	for _, badAuth := range []string{
		"ftp://accounts.example.invalid/auth",
		"https://user@accounts.example.invalid/auth",
		"https://accounts.example.invalid/auth#frag",
		"https:///missing-host",
	} {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-r280",
			ClientSecret: "secret-r280",
			AuthURL:      badAuth,
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth(%q): %v", badAuth, err)
		}
		rec := httptest.NewRecorder()
		g.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/start", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("bad AuthURL %q status=%d, want 500", badAuth, rec.Code)
		}
	}

	// IAP-protected HandleStart + HandleCallback edge cases.
	key := r280NewECKey(t)
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	jwksBody, _ := json.Marshal(map[string]any{"keys": []any{r280JWKEntry("k1", "sig", "ES256", &key.PublicKey)}})
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r280",
		AdminEmails: ParseAdminEmails("admin@example.invalid"),
		JWKURL:      "https://iap.example.invalid/jwks",
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r280RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return r280Resp(http.StatusOK, string(jwksBody)), nil
	})}

	var revokeCalls atomic.Int32
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:      "client-r280",
		ClientSecret:  "secret-r280",
		AuthURL:       "https://accounts.example.invalid/auth",
		TokenURL:      "https://oauth.example.invalid/token",
		UserInfoURL:   "https://oauth.example.invalid/userinfo",
		RevokeURL:     "https://oauth.example.invalid/revoke",
		PublicBaseURL: "https://quiz.example.invalid/",
		CookieKey:     []byte("r280-oauth-cookie-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	g.httpClient = &http.Client{Transport: r280RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/token":
			hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
			pay := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`))
			sig := base64.RawURLEncoding.EncodeToString([]byte("stub"))
			return r280Resp(http.StatusOK, `{"access_token":"tok-r280","expires_in":3600,"token_type":"Bearer","id_token":"`+hdr+`.`+pay+`.`+sig+`"}`), nil
		case "/revoke":
			revokeCalls.Add(1)
			return r280Resp(http.StatusOK, `{}`), nil
		default:
			return r280Resp(http.StatusNotFound, `{}`), nil
		}
	})}

	// Missing IAP -> 401; unauthorized IAP -> 403.
	rec = httptest.NewRecorder()
	g.HandleStart(iap)(rec, httptest.NewRequest(http.MethodGet, "/start", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("HandleStart missing IAP status=%d, want 401", rec.Code)
	}
	unauthJWT := r280SignJWT(t, key, map[string]any{"alg": "ES256", "kid": "k1"}, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/r280",
		"email": "guest@example.invalid",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})
	rUnauth := httptest.NewRequest(http.MethodGet, "/start", nil)
	rUnauth.Header.Set(IAPAssertionHeader, unauthJWT)
	rec = httptest.NewRecorder()
	g.HandleStart(iap)(rec, rUnauth)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("HandleStart unauth IAP status=%d, want 403", rec.Code)
	}

	// Authorized HandleStart sets login_hint and sanitizes open-redirect return_to.
	adminJWT := r280SignJWT(t, key, map[string]any{"alg": "ES256", "kid": "k1"}, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/r280",
		"email": "admin@example.invalid",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})
	rStart := httptest.NewRequest(http.MethodGet, "/start?return_to=https://evil.example.invalid/x", nil)
	rStart.Header.Set(IAPAssertionHeader, adminJWT)
	rec = httptest.NewRecorder()
	g.HandleStart(iap)(rec, rStart)
	if rec.Code != http.StatusFound {
		t.Fatalf("HandleStart ok status=%d, want 302", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	if loc.Query().Get("login_hint") != "admin@example.invalid" || loc.Query().Get("prompt") != "" {
		t.Fatalf("unexpected OAuth query params: %s", loc.RawQuery)
	}
	if loc.Query().Get("redirect_uri") != "https://quiz.example.invalid/api/oauth/google/callback" {
		t.Fatalf("unexpected redirect_uri: %q", loc.Query().Get("redirect_uri"))
	}
	var stateCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing oauth state cookie")
	}

	// Duplicate state query param -> state_mismatch.
	rDupState := httptest.NewRequest(http.MethodGet, "/cb?state=a&state=b&code=x", nil)
	rDupState.AddCookie(stateCookie)
	rec = httptest.NewRecorder()
	g.HandleCallback(nil)(rec, rDupState)
	if !strings.Contains(rec.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("expected state_mismatch, got %q", rec.Header().Get("Location"))
	}

	// Duplicate code / overlong code -> invalid_code.
	stateVal := loc.Query().Get("state")
	for _, q := range []string{
		"state=" + url.QueryEscape(stateVal) + "&code=a&code=b",
		"state=" + url.QueryEscape(stateVal) + "&code=" + strings.Repeat("c", maxOAuthCodeLen+1),
	} {
		rCB := httptest.NewRequest(http.MethodGet, "/cb?"+q, nil)
		rCB.AddCookie(stateCookie)
		rec = httptest.NewRecorder()
		g.HandleCallback(nil)(rec, rCB)
		if !strings.Contains(rec.Header().Get("Location"), "oauth_error=invalid_code") {
			t.Fatalf("query %q expected invalid_code, got %q", q, rec.Header().Get("Location"))
		}
	}

	// Nonce mismatch triggers best-effort revoke and redirects with nonce_mismatch.
	rNonce := httptest.NewRequest(http.MethodGet, "/cb?state="+url.QueryEscape(stateVal)+"&code=okcode", nil)
	rNonce.AddCookie(stateCookie)
	rec = httptest.NewRecorder()
	g.HandleCallback(nil)(rec, rNonce)
	if !strings.Contains(rec.Header().Get("Location"), "oauth_error=nonce_mismatch") {
		t.Fatalf("expected nonce_mismatch, got %q", rec.Header().Get("Location"))
	}
	if revokeCalls.Load() != 1 {
		t.Fatalf("expected 1 revoke call on nonce mismatch, got %d", revokeCalls.Load())
	}

	// Mismatched IAP email against savedState.ExpectedEmail -> unauthorized_email.
	sealedOther, err := g.sealJSONWithAAD(oauthStatePayload{
		State:         "st-mismatch",
		Nonce:         "n-1",
		CodeVerifier:  "ver-1",
		ExpectedEmail: "other@example.invalid",
		ReturnTo:      "/host",
		ExpiresAt:     now.Add(5 * time.Minute).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}
	rIAPMismatch := httptest.NewRequest(http.MethodGet, "/cb?state=st-mismatch&code=okcode", nil)
	rIAPMismatch.Header.Set(IAPAssertionHeader, adminJWT)
	rIAPMismatch.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedOther})
	rec = httptest.NewRecorder()
	g.HandleCallback(iap)(rec, rIAPMismatch)
	if rec.Header().Get("Location") != "/host?oauth_error=unauthorized_email" {
		t.Fatalf("expected /host?oauth_error=unauthorized_email, got %q", rec.Header().Get("Location"))
	}

	// No-IAP HandleStart sets prompt=select_account.
	rec = httptest.NewRecorder()
	g.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil))
	locNoIAP, _ := url.Parse(rec.Header().Get("Location"))
	if locNoIAP.Query().Get("prompt") != "select_account" {
		t.Fatalf("expected prompt=select_account without IAP, got %s", locNoIAP.RawQuery)
	}
}

func TestAuthHardenR280IAPVerifyProxyAssertionAndKeyRefreshEdges(t *testing.T) {
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	proxyKey := DeriveSubkey([]byte("r280-proxy-secret"), subkeyLabelProxyHMAC)
	jwt := "hdr.pay.sig"

	if verifyProxyAssertionWithKey(nil, jwt, "1.aa", now) {
		t.Fatal("empty proxy key must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt+"\x00", "1.aa", now) {
		t.Fatal("unsafe rune in JWT must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, "01.aa", now) {
		t.Fatal("non-canonical timestamp must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, "1.aa", time.Unix(0, 0)) {
		t.Fatal("unixNow <= 0 must fail")
	}

	validAuth := SignProxyAssertion([]byte("r280-proxy-secret"), jwt, now)
	if !verifyProxyAssertionWithKey(proxyKey, jwt, validAuth, now.Add(proxyAuthMaxSkewSec*time.Second)) {
		t.Fatal("exact +maxSkew must pass")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, validAuth, now.Add((proxyAuthMaxSkewSec+1)*time.Second)) {
		t.Fatal("+maxSkew+1 must fail")
	}
	if !verifyProxyAssertionWithKey(proxyKey, jwt, validAuth, now.Add(-proxyAuthMaxSkewSec*time.Second)) {
		t.Fatal("exact -maxSkew must pass")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, validAuth, now.Add(-(proxyAuthMaxSkewSec+1)*time.Second)) {
		t.Fatal("-maxSkew-1 must fail")
	}
	parts := strings.Split(validAuth, ".")
	if verifyProxyAssertionWithKey(proxyKey, jwt, parts[0]+"."+strings.ToUpper(parts[1]), now) {
		t.Fatal("uppercase hex proxy MAC must fail")
	}

	// Nil verifier checks.
	var nilIAP *IAPVerifier
	if _, err := nilIAP.getKey(context.Background(), "k1"); err != ErrIAPInvalidToken {
		t.Fatalf("nil getKey err=%v, want ErrIAPInvalidToken", err)
	}
	if err := nilIAP.refreshKeys(context.Background()); err != ErrIAPInvalidToken {
		t.Fatalf("nil refreshKeys err=%v, want ErrIAPInvalidToken", err)
	}
	if err := nilIAP.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("nil fetchAndStoreKeys must fail")
	}

	// Ambiguous duplicate kid dropped; identical duplicate kid preserved; invalid entries skipped.
	keyA := r280NewECKey(t)
	keyB := r280NewECKey(t)
	keyKeep := r280NewECKey(t)
	jwksJSON, _ := json.Marshal(map[string]any{
		"keys": []any{
			r280JWKEntry("dup", "sig", "ES256", &keyA.PublicKey),
			r280JWKEntry("dup", "sig", "ES256", &keyB.PublicKey),
			r280JWKEntry("keep", "sig", "ES256", &keyKeep.PublicKey),
			r280JWKEntry("keep", "sig", "ES256", &keyKeep.PublicKey),
			r280JWKEntry("bad use", "sig", "ES256", &keyA.PublicKey),
			r280JWKEntry("wrong-use", "enc", "ES256", &keyA.PublicKey),
			r280JWKEntry("wrong-alg", "sig", "RS256", &keyA.PublicKey),
			map[string]any{"kid": "offcurve", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString([]byte{1}), "y": base64.RawURLEncoding.EncodeToString([]byte{1})},
		},
	})
	var fetchMode atomic.Int32
	var fetchCount atomic.Int32
	blockCh := make(chan struct{})
	inFetch := make(chan struct{}, 1)

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r280",
		AdminEmails: ParseAdminEmails("admin@example.invalid"),
		JWKURL:      "https://iap.example.invalid/jwks",
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{Transport: r280RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
		fetchCount.Add(1)
		switch fetchMode.Load() {
		case 0:
			return r280Resp(http.StatusOK, string(jwksJSON)), nil
		case 1:
			return r280Resp(http.StatusInternalServerError, `{}`), nil
		case 2:
			return nil, nil
		case 3:
			return r280Resp(http.StatusOK, strings.Repeat(" ", (1<<20)+10)), nil
		case 4:
			select {
			case inFetch <- struct{}{}:
			default:
			}
			<-blockCh
			return r280Resp(http.StatusOK, string(jwksJSON)), nil
		default:
			return r280Resp(http.StatusOK, `{"keys":[]}`), nil
		}
	})}

	// Fetch 0: loads keep, drops ambiguous dup.
	if _, err := v.getKey(context.Background(), "dup"); err != ErrIAPUnknownKey {
		t.Fatalf("ambiguous kid err=%v, want ErrIAPUnknownKey", err)
	}
	if _, err := v.getKey(context.Background(), "keep"); err != nil {
		t.Fatalf("expected keep key available, got %v", err)
	}
	// Cooldown prevents refetch for unknown kid when keys are cached.
	prevFetches := fetchCount.Load()
	if _, err := v.getKey(context.Background(), "never-seen"); err != ErrIAPUnknownKey {
		t.Fatalf("cooldown unknown kid err=%v, want ErrIAPUnknownKey", err)
	}
	if fetchCount.Load() != prevFetches {
		t.Fatal("expected cooldown to prevent outbound JWK refetch")
	}

	// Expire cache and cooldown, then transient 500 falls back to stale cached key.
	now = now.Add(2 * jwkCacheTTL)
	fetchMode.Store(1)
	if _, err := v.getKey(context.Background(), "keep"); err != nil {
		t.Fatalf("expected stale cache fallback on 500, got %v", err)
	}

	// Direct fetchAndStoreKeys edge errors: nil response (rejected by net/http Client.Do), oversized body, empty valid keys.
	fetchMode.Store(2)
	if err := v.fetchAndStoreKeys(context.Background()); err == nil || (!strings.Contains(err.Error(), "nil *Response") && !strings.Contains(err.Error(), "empty response")) {
		t.Fatalf("expected nil/empty response error, got %v", err)
	}
	fetchMode.Store(3)
	if err := v.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected too large error, got %v", err)
	}
	fetchMode.Store(5)
	if err := v.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "no valid P-256") {
		t.Fatalf("expected no valid P-256 error, got %v", err)
	}

	// In-flight singleflight wait honors canceled caller context.
	v.mu.Lock()
	v.keys = make(map[string]*ecdsa.PublicKey)
	v.fetchedAt = time.Time{}
	v.mu.Unlock()
	fetchMode.Store(4)
	doneFirst := make(chan error, 1)
	go func() {
		doneFirst <- v.refreshKeys(context.Background())
	}()
	<-inFetch
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.refreshKeys(cctx); err != context.Canceled {
		t.Fatalf("canceled waiter err=%v, want context.Canceled", err)
	}
	close(blockCh)
	if err := <-doneFirst; err != nil {
		t.Fatalf("leader refresh err=%v", err)
	}

	// VerifyToken boundary rejections: crit header, nbf >= exp, exp <= iat, nbf < 0, Kelvin sign non-alias.
	badCases := []struct {
		name   string
		header map[string]any
		claims map[string]any
	}{
		{
			name:   "crit header",
			header: map[string]any{"alg": "ES256", "kid": "keep", "crit": []string{"exp"}},
			claims: map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "admin@example.invalid", "iat": now.Unix() - 5, "exp": now.Unix() + 60},
		},
		{
			name:   "nbf >= exp",
			header: map[string]any{"alg": "ES256", "kid": "keep"},
			claims: map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "admin@example.invalid", "iat": now.Unix() - 5, "nbf": now.Unix() + 60, "exp": now.Unix() + 60},
		},
		{
			name:   "nbf < 0",
			header: map[string]any{"alg": "ES256", "kid": "keep"},
			claims: map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "admin@example.invalid", "iat": now.Unix() - 5, "nbf": -1, "exp": now.Unix() + 60},
		},
		{
			name:   "exp <= iat",
			header: map[string]any{"alg": "ES256", "kid": "keep"},
			claims: map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "admin@example.invalid", "iat": now.Unix() + 10, "exp": now.Unix() + 10},
		},
	}
	for _, tc := range badCases {
		tok := r280SignJWT(t, keyKeep, tc.header, tc.claims)
		if _, err := v.VerifyToken(context.Background(), tok, now); err != ErrIAPInvalidToken {
			t.Fatalf("%s: err=%v, want ErrIAPInvalidToken", tc.name, err)
		}
	}
	// Non-ASCII Kelvin sign must not alias ASCII 'k' in admin allowlist.
	v.mu.Lock()
	v.cfg.AdminEmails = ParseAdminEmails("k@example.invalid")
	v.mu.Unlock()
	kelvinTok := r280SignJWT(t, keyKeep, map[string]any{"alg": "ES256", "kid": "keep"}, map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "\u212a@example.invalid", "iat": now.Unix() - 5, "exp": now.Unix() + 60,
	})
	if _, err := v.VerifyToken(context.Background(), kelvinTok, now); err != ErrIAPUnauthorized {
		t.Fatalf("Kelvin sign email must fail allowlist with ErrIAPUnauthorized, got %v", err)
	}
	// Valid big.Int unused import check guard.
	_ = big.NewInt(0)
}

func TestAuthHardenR280SignerDecodeStrictJSONAndVerifyMACEdges(t *testing.T) {
	// Nil signer methods fail closed.
	var nilSigner *Signer
	if nilSigner.SignHost("ABCD") != "" || nilSigner.SignHostWithTTL("ABCD", time.Minute) != "" ||
		nilSigner.SignPlayer("ABCD", "p1") != "" || nilSigner.SignPlayerWithTTL("ABCD", "p1", time.Minute) != "" ||
		nilSigner.KeyMaterial() != nil || nilSigner.macHex("p") != "" || nilSigner.verifyMAC("p", "aa") {
		t.Fatal("nil Signer methods must fail closed")
	}
	if role, pid, ok := nilSigner.Verify("x", "ABCD"); ok || role != "" || pid != "" {
		t.Fatalf("nil Verify must fail closed, got %q %q %v", role, pid, ok)
	}

	// Empty secret creates random working signer.
	s, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner empty: %v", err)
	}
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	if s.SignHostWithTTL("AB|CD", time.Minute) != "" || s.SignPlayerWithTTL("ABCD", "p\u200b1", time.Minute) != "" {
		t.Fatal("invalid token chars must be rejected")
	}
	hostTok := s.SignHostWithTTL("abcd", 0) // ttl <= 0 uses DefaultSessionTTL
	if role, pid, ok := s.VerifyAt(hostTok, "ABCD", now.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost || pid != "" {
		t.Fatalf("expected valid host token 1s before expiry, got %q %q %v", role, pid, ok)
	}
	if _, _, ok := s.VerifyAt(hostTok, "ABCD", now.Add(DefaultSessionTTL)); ok {
		t.Fatal("expected expired host token at exact exp boundary")
	}
	// Non-ASCII sharp-s must not fold to SS.
	if _, _, ok := s.VerifyAt(s.SignHost("SS"), "\u00df", now); ok {
		t.Fatal("non-ASCII sharp-s must not alias SS")
	}
	// Leading zero in exp, uppercase hex MAC, wrong-length MAC, wrong prefix.
	parts := strings.Split(hostTok, "|")
	if _, _, ok := s.VerifyAt("h|ABCD|0"+parts[2]+"|"+parts[3], "ABCD", now); ok {
		t.Fatal("leading zero exp must fail")
	}
	if _, _, ok := s.VerifyAt("h|ABCD|"+parts[2]+"|"+strings.ToUpper(parts[3]), "ABCD", now); ok {
		t.Fatal("uppercase hex MAC must fail")
	}
	if _, _, ok := s.VerifyAt("x|ABCD|"+parts[2]+"|"+parts[3], "ABCD", now); ok {
		t.Fatal("unknown role prefix must fail")
	}
	if s.verifyMAC("payload", "abcd") {
		t.Fatal("short MAC must fail")
	}
	if s.verifyMAC("payload", strings.Repeat("Z", sha256.Size*2)) {
		t.Fatal("non-hex MAC must fail")
	}

	// decodeStrictJSONObject edge cases.
	for _, tc := range []struct {
		name string
		raw  []byte
		keys []string
	}{
		{"invalid utf8", []byte{0xff, 0xfe}, nil},
		{"array", []byte(`[1,2]`), nil},
		{"duplicate key", []byte(`{"a":1,"a":2}`), nil},
		{"non-canonical casing", []byte(`{"Email":"u@example.invalid"}`), []string{"email"}},
		{"trailing garbage", []byte(`{"a":1} {}`), nil},
		{"unclosed object", []byte(`{"a":1`), nil},
	} {
		var dst map[string]any
		if err := decodeStrictJSONObject(tc.raw, tc.keys, &dst); err == nil {
			t.Fatalf("decodeStrictJSONObject(%s) expected error", tc.name)
		}
	}

	// IsTrustedProxyAddr and IsHTTPS edge cases.
	if !IsTrustedProxyAddr("100.64.0.1:8080") || !IsTrustedProxyAddr("100.127.255.254") {
		t.Fatal("expected CGNAT proxy range trusted")
	}
	if IsTrustedProxyAddr("100.63.255.255:8080") || IsTrustedProxyAddr("100.128.0.1") || IsTrustedProxyAddr("not-an-ip") {
		t.Fatal("expected out-of-range/invalid proxy addr untrusted")
	}
	if !IsTrustedProxyAddr("[::ffff:127.0.0.1]:443") {
		t.Fatal("expected IPv4-mapped loopback trusted")
	}
	rTLS := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/", nil)
	rTLS.TLS = &tls.ConnectionState{}
	if !IsHTTPS(rTLS) {
		t.Fatal("expected r.TLS != nil to report HTTPS")
	}
	rTrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/", nil)
	rTrusted.RemoteAddr = "100.64.0.10:1234"
	rTrusted.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(rTrusted) {
		t.Fatal("expected trusted proxy X-Forwarded-Proto=https, http to report HTTPS")
	}
	rUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/", nil)
	rUntrusted.RemoteAddr = "198.51.100.20:1234"
	rUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(rUntrusted) {
		t.Fatal("expected untrusted peer X-Forwarded-Proto ignored")
	}
}

func TestAuthHardenR280ConcurrentOAuthIAPAndSignerRace(t *testing.T) {
	key := r280NewECKey(t)
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	jwksBody, _ := json.Marshal(map[string]any{"keys": []any{r280JWKEntry("k-race", "sig", "ES256", &key.PublicKey)}})
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r280",
		AdminEmails: ParseAdminEmails("admin@example.invalid"),
		JWKURL:      "https://iap.example.invalid/jwks",
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r280RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return r280Resp(http.StatusOK, string(jwksBody)), nil
	})}
	tok := r280SignJWT(t, key, map[string]any{"alg": "ES256", "kid": "k-race"}, map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/r280", "email": "admin@example.invalid",
		"iat": now.Unix() - 5, "exp": now.Unix() + 300,
	})

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-race",
		ClientSecret: "secret-race",
		AuthURL:      "https://accounts.example.invalid/auth",
		RevokeURL:    "https://oauth.example.invalid/revoke",
		CookieKey:    []byte("r280-race-cookie-key-0123456789"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	g.httpClient = &http.Client{Transport: r280RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return r280Resp(http.StatusOK, `{}`), nil
	})}
	sessVal, err := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "admin@example.invalid",
		AccessToken: "tok-race",
		ExpiresAt:   now.Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("seal session: %v", err)
	}

	signer, err := NewSigner("r280-signer-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }
	proxySecret := []byte("r280-proxy-race-secret")

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set(IAPAssertionHeader, tok)
				if _, err := iap.VerifyRequest(context.Background(), r); err != nil {
					t.Errorf("VerifyRequest(%d,%d): %v", id, j, err)
				}

				sig := SignProxyAssertion(proxySecret, tok, now)
				if !VerifyProxyAssertion(proxySecret, tok, sig, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}

				ht := signer.SignHost("RACE")
				pt := signer.SignPlayer("RACE", "p-race")
				if role, _, ok := signer.VerifyAt(ht, "RACE", now); !ok || role != RoleHost {
					t.Errorf("host verify failed")
				}
				if role, pid, ok := signer.VerifyAt(pt, "RACE", now); !ok || role != RolePlayer || pid != "p-race" {
					t.Errorf("player verify failed")
				}

				rs := httptest.NewRequest(http.MethodGet, "/start", nil)
				rs.Header.Set(IAPAssertionHeader, tok)
				g.HandleStart(iap)(httptest.NewRecorder(), rs)

				rRead := httptest.NewRequest(http.MethodGet, "/", nil)
				rRead.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sessVal})
				if _, ok := g.ReadSession(rRead); !ok {
					t.Errorf("ReadSession failed")
				}
				g.HandleDisconnect()(httptest.NewRecorder(), rRead)
			}
		}(i)
	}
	wg.Wait()
}
