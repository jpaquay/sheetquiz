package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r283RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r283RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r283ECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	return k
}

func r283JWK(kid string, pub *ecdsa.PublicKey, kty, crv, use, alg string) map[string]any {
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	return map[string]any{
		"kid": kid,
		"kty": kty,
		"crv": crv,
		"use": use,
		"alg": alg,
		"x":   base64.RawURLEncoding.EncodeToString(x),
		"y":   base64.RawURLEncoding.EncodeToString(y),
	}
}

func r283UnsignedIDToken(payloadJSON string) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	pay := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	return hdr + "." + pay + ".sig"
}

func r283SignJWT(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrJSON, err := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	payJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR283GoogleOAuthRedirectSanitizeAndErrorEdges(t *testing.T) {
	master := []byte("r283-oauth-master-key-0123456789")
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r283",
		ClientSecret: "client-secret-r283",
		CookieKey:    master,
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	if g.cfg.AuthURL != DefaultGoogleAuthURL || g.cfg.TokenURL != DefaultGoogleTokenURL ||
		g.cfg.UserInfoURL != DefaultGoogleUserURL || g.cfg.RevokeURL != DefaultGoogleRevokeURL {
		t.Fatalf("expected default Google OAuth URLs, got %+v", g.cfg)
	}
	if g.cfg.CookieKey != nil {
		t.Fatal("expected stored cfg.CookieKey to be cleared")
	}

	hostCases := []struct {
		raw  string
		want string
	}{
		{"quiz.example.com, other.example.com", "quiz.example.com"},
		{"quiz.example.com:8443", "quiz.example.com:8443"},
		{"[2001:db8::1]:8443", "[2001:db8::1]:8443"},
		{"quiz.example.com:", ""},
		{"quiz.example.com:0", ""},
		{"quiz.example.com:080", ""},
		{"quiz.example.com:65536", ""},
		{"user@quiz.example.com", ""},
		{"quiz.example.com/path", ""},
		{"quiz\u200b.example.com", ""},
		{strings.Repeat("a", 254), ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHostHeader(tc.raw); got != tc.want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// redirectURL precedence: explicit RedirectURL > PublicBaseURL > trusted X-Forwarded-Host > r.Host > localhost.
	gExp, _ := NewGoogleOAuth(GoogleOAuthConfig{
		RedirectURL:   "https://explicit.example.com/cb",
		PublicBaseURL: "https://public.example.com",
	})
	req := httptest.NewRequest(http.MethodGet, "https://req.example.com/start", nil)
	if got := gExp.redirectURL(req); got != "https://explicit.example.com/cb" {
		t.Fatalf("explicit redirectURL = %q", got)
	}
	gPub, _ := NewGoogleOAuth(GoogleOAuthConfig{PublicBaseURL: "https://public.example.com/"})
	if got := gPub.redirectURL(req); got != "https://public.example.com/api/oauth/google/callback" {
		t.Fatalf("public redirectURL = %q", got)
	}
	reqUntrusted := httptest.NewRequest(http.MethodGet, "https://host.example.com/start", nil)
	reqUntrusted.RemoteAddr = "203.0.113.9:4321"
	reqUntrusted.Header.Set("X-Forwarded-Host", "spoof.example.com")
	if got := g.redirectURL(reqUntrusted); got != "https://host.example.com/api/oauth/google/callback" {
		t.Fatalf("untrusted redirectURL = %q", got)
	}
	reqTrusted := httptest.NewRequest(http.MethodGet, "http://internal.example/start", nil)
	reqTrusted.RemoteAddr = "127.0.0.1:8080"
	reqTrusted.Header.Set("X-Forwarded-Host", "fwd.example.com, extra.example.com")
	if got := g.redirectURL(reqTrusted); got != "http://fwd.example.com/api/oauth/google/callback" {
		t.Fatalf("trusted redirectURL = %q", got)
	}
	if got := g.redirectURL(nil); got != "http://localhost/api/oauth/google/callback" {
		t.Fatalf("nil req redirectURL = %q", got)
	}

	// sanitizeOAuthError, constantTimeEqualFold, sanitizeReturnTo, randomURLToken.
	errCases := map[string]string{
		"":                      "oauth_error",
		"access_denied":         "access_denied",
		"err_1-2.3":             "err_1-2.3",
		"<script>alert(1)":      "oauth_error",
		strings.Repeat("x", 65): "oauth_error",
	}
	for in, want := range errCases {
		if got := sanitizeOAuthError(in); got != want {
			t.Errorf("sanitizeOAuthError(%q) = %q, want %q", in, got, want)
		}
	}
	if constantTimeEqualFold("", "") || constantTimeEqualFold(" ", "") {
		t.Fatal("empty strings must not compare equal in constantTimeEqualFold")
	}
	if !constantTimeEqualFold(" User@Example.COM ", "user@example.com") {
		t.Fatal("expected ASCII case-insensitive equality")
	}
	if sanitizeReturnTo("/host") != "/host" || sanitizeReturnTo("/host/extra") != "/" || sanitizeReturnTo("https://evil.example") != "/" {
		t.Fatal("sanitizeReturnTo mismatch")
	}
	if _, err := randomURLToken(0); err == nil {
		t.Fatal("expected error for randomURLToken(0)")
	}
	if _, err := randomURLToken(-4); err == nil {
		t.Fatal("expected error for randomURLToken(-4)")
	}

	// HandleStart edge cases: unconfigured 503, bad AuthURL 500, IAP unauthorized 403, IAP login_hint.
	var unconf *GoogleOAuth
	rec503 := httptest.NewRecorder()
	unconf.HandleStart(nil).ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/start", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured HandleStart code = %d, want 503", rec503.Code)
	}

	for _, badAuth := range []string{"/relative", "ftp://oauth.example.com/auth", "https://u:p@oauth.example.com/auth", "https://oauth.example.com/auth#frag"} {
		gb, _ := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthURL:      badAuth,
			CookieKey:    master,
		})
		rec := httptest.NewRecorder()
		gb.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/start", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("HandleStart bad AuthURL %q code = %d, want 500", badAuth, rec.Code)
		}
	}

	priv := r283ECKey(t)
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      "https://iap.example.com/jwks",
	})
	iap.mu.Lock()
	iap.keys["k1"] = &priv.PublicKey
	iap.fetchedAt = time.Now()
	iap.mu.Unlock()
	iap.now = func() time.Time { return time.Unix(1_700_000_000, 0) }

	// Unauthorized email -> 403.
	tokDenied := r283SignJWT(t, priv, "k1", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/quiz",
		"email": "denied@example.com",
		"exp":   1_700_000_600,
		"iat":   1_699_999_990,
	})
	req403 := httptest.NewRequest(http.MethodGet, "/start", nil)
	req403.Header.Set(IAPAssertionHeader, tokDenied)
	rec403 := httptest.NewRecorder()
	g.HandleStart(iap).ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("HandleStart unauthorized IAP code = %d, want 403", rec403.Code)
	}

	// Authorized email -> 302 with login_hint and no prompt=select_account.
	tokOK := r283SignJWT(t, priv, "k1", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/quiz",
		"email": "admin@example.com",
		"exp":   1_700_000_600,
		"iat":   1_699_999_990,
	})
	req302 := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
	req302.Header.Set(IAPAssertionHeader, tokOK)
	rec302 := httptest.NewRecorder()
	g.HandleStart(iap).ServeHTTP(rec302, req302)
	if rec302.Code != http.StatusFound {
		t.Fatalf("HandleStart authorized IAP code = %d, want 302", rec302.Code)
	}
	loc, err := url.Parse(rec302.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	if loc.Query().Get("login_hint") != "admin@example.com" || loc.Query().Get("prompt") != "" {
		t.Fatalf("unexpected OAuth redirect query: %v", loc.Query())
	}
}

func TestAuthHardenR283OAuthNonceSealedAADAndRevokeEdges(t *testing.T) {
	badTokens := []struct {
		tok   string
		nonce string
	}{
		{r283UnsignedIDToken(`{"nonce":"n1"}`), ""},
		{"two.parts", "n1"},
		{"a.b=pad.c", "n1"},
		{r283UnsignedIDToken(`{"Nonce":"n1"}`), "n1"},
		{r283UnsignedIDToken(`{"nonce":"n1","nonce":"n1"}`), "n1"},
		{r283UnsignedIDToken(`{"nonce":"n1"} trailing`), "n1"},
		{r283UnsignedIDToken(`{"nonce":"n1\u0007"}`), "n1"},
		{r283UnsignedIDToken(`{"nonce":"other"}`), "n1"},
	}
	for _, tc := range badTokens {
		if err := verifyIDTokenNonce(tc.tok, tc.nonce); err == nil {
			t.Errorf("verifyIDTokenNonce(%q, %q) expected error", tc.tok, tc.nonce)
		}
	}
	if err := verifyIDTokenNonce(r283UnsignedIDToken(`{"nonce":"n1"}`), "n1"); err != nil {
		t.Fatalf("verifyIDTokenNonce valid unexpected err: %v", err)
	}

	// nil receiver and AAD isolation.
	var nilG *GoogleOAuth
	if _, err := nilG.sealJSONWithAAD(map[string]string{"k": "v"}, "aad"); err == nil {
		t.Fatal("expected error sealing on nil GoogleOAuth")
	}
	if err := nilG.openJSONWithAAD("abc", &map[string]string{}, "aad"); err == nil {
		t.Fatal("expected error opening on nil GoogleOAuth")
	}

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		CookieKey:    []byte("r283-aad-key-0123456789abcdef012"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	sealedState, err := g.sealJSONWithAAD(GoogleOAuthSession{AccessToken: "tok", Email: "u@example.com", ExpiresAt: 2_000_000_000}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	var out GoogleOAuthSession
	if err := g.openJSONWithAAD(sealedState, &out, oauthAADSession); err == nil {
		t.Fatal("expected AAD mismatch error opening state ciphertext as session")
	}
	if err := g.openJSONWithAAD(sealedState+" ", &out, oauthAADState); err == nil {
		t.Fatal("expected whitespace ciphertext rejection")
	}
	if err := g.openJSONWithAAD(strings.Repeat("a", maxOAuthCookieLen+1), &out, oauthAADState); err == nil {
		t.Fatal("expected oversized ciphertext rejection")
	}

	// ReadSession boundary at now+30 vs now+31 and MaxInt64 overflow guard.
	now := time.Unix(1_700_000_000, 0)
	g.now = func() time.Time { return now }
	if _, ok := g.ReadSession(nil); ok {
		t.Fatal("ReadSession(nil) must return false")
	}
	makeSessReq := func(tok string, exp int64) *http.Request {
		v, err := g.sealJSONWithAAD(GoogleOAuthSession{AccessToken: tok, Email: "user@example.com", ExpiresAt: exp}, oauthAADSession)
		if err != nil {
			t.Fatalf("seal session: %v", err)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: v})
		return r
	}
	if _, ok := g.ReadSession(makeSessReq("dummy-access-tok", now.Unix()+30)); ok {
		t.Fatal("session expiring at exact now+30 must be rejected")
	}
	if _, ok := g.ReadSession(makeSessReq("dummy-access-tok", now.Unix()+31)); !ok {
		t.Fatal("session expiring at now+31 must be accepted")
	}
	if _, ok := g.ReadSession(makeSessReq("tok\x00bad", now.Unix()+3600)); ok {
		t.Fatal("session with unsafe char in access token must be rejected")
	}
	g.now = func() time.Time { return time.Unix(math.MaxInt64-10, 0) }
	if _, ok := g.ReadSession(makeSessReq("dummy-access-tok", math.MaxInt64)); ok {
		t.Fatal("unixNow > MaxInt64-30 must fail closed")
	}

	// Offline HTTP client error paths for revokeToken, exchangeCode, fetchUserEmail.
	g.httpClient = nil
	if _, err := g.exchangeCode(context.Background(), "code", "https://example.com/cb", "verifier"); err == nil {
		t.Fatal("expected error when httpClient is nil")
	}
	g.httpClient = &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("upstream error")),
		}, nil
	})}
	if err := g.revokeToken(context.Background(), "dummy-tok"); err == nil {
		t.Fatal("expected error on 502 from revokeToken")
	}
	if _, err := g.fetchUserEmail(context.Background(), "dummy-tok"); err == nil {
		t.Fatal("expected error on 502 from fetchUserEmail")
	}
}

func TestAuthHardenR283IAPProxyAssertionKeyRefreshAndSignerEdges(t *testing.T) {
	proxyKey := DeriveSubkey([]byte("r283-proxy-secret-0123456789abcd"), subkeyLabelProxyHMAC)
	now := time.Unix(1_700_000_000, 0)
	validSig := SignProxyAssertion([]byte("r283-proxy-secret-0123456789abcd"), "header.payload.sig", now)
	if !verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", validSig, now) {
		t.Fatal("expected valid proxy assertion to pass")
	}
	if !verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", validSig, now.Add(proxyAuthMaxSkewSec*time.Second)) {
		t.Fatal("expected exact +maxSkew proxy assertion to pass")
	}
	if verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", validSig, now.Add((proxyAuthMaxSkewSec+1)*time.Second)) {
		t.Fatal("expected +(maxSkew+1) proxy assertion to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", validSig, now.Add(-(proxyAuthMaxSkewSec+1)*time.Second)) {
		t.Fatal("expected -(maxSkew+1) proxy assertion to fail")
	}
	if verifyProxyAssertionWithKey(nil, "a.b.c", validSig, now) {
		t.Fatal("empty key must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, "a.b.c", "0"+validSig, now) {
		t.Fatal("leading zero timestamp must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", strings.ToUpper(validSig), now) {
		t.Fatal("uppercase hex MAC must fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, "header.payload.sig", validSig, time.Unix(0, 0)) {
		t.Fatal("unixNow <= 0 must fail")
	}

	// getKey nil receiver, fallback on stale cache + transient error, unknown key after cooldown.
	var nilIAP *IAPVerifier
	if _, err := nilIAP.getKey(context.Background(), "k1"); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nilIAP.getKey err = %v, want ErrIAPInvalidToken", err)
	}

	goodKey := r283ECKey(t)
	dupKeyA := r283ECKey(t)
	dupKeyB := r283ECKey(t)
	offCurve := r283JWK("off", goodKey.Public().(*ecdsa.PublicKey), "EC", "P-256", "sig", "ES256")
	offCurve["x"] = base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3})
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []any{
			r283JWK("wrong-kty", &goodKey.PublicKey, "RSA", "P-256", "sig", "ES256"),
			r283JWK("wrong-use", &goodKey.PublicKey, "EC", "P-256", "enc", "ES256"),
			r283JWK("bad\x00kid", &goodKey.PublicKey, "EC", "P-256", "sig", "ES256"),
			offCurve,
			r283JWK("ambig", &dupKeyA.PublicKey, "EC", "P-256", "sig", "ES256"),
			r283JWK("ambig", &dupKeyB.PublicKey, "EC", "P-256", "sig", "ES256"),
			r283JWK("good", &goodKey.PublicKey, "EC", "P-256", "sig", "ES256"),
			r283JWK("good", &goodKey.PublicKey, "EC", "P-256", "sig", "ES256"),
		},
	})

	var fetchMode atomic.Int32
	iap := NewIAPVerifier(IAPConfig{Audience: "/projects/1/apps/quiz", JWKURL: "https://iap.example.com/jwks"})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch fetchMode.Load() {
		case 0:
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(jwksBody)))}, nil
		case 1:
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"keys":[]}`))}, nil
		case 2:
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("x", (1<<20)+16)))}, nil
		default:
			return nil, errors.New("network down")
		}
	})}

	// Mode 0: parses only "good"; drops wrong-kty, wrong-use, unsafe kid, off-curve, and ambiguous "ambig".
	if got, err := iap.getKey(context.Background(), "good"); err != nil || got.X.Cmp(goodKey.X) != 0 {
		t.Fatalf("expected good key, got err=%v", err)
	}
	if _, err := iap.getKey(context.Background(), "ambig"); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("ambiguous kid err = %v, want ErrIAPUnknownKey", err)
	}

	// Expire cache and simulate transient network error -> falls back to cached "good".
	iap.mu.Lock()
	iap.fetchedAt = now.Add(-jwkCacheTTL - time.Minute)
	iap.mu.Unlock()
	iap.refreshMu.Lock()
	iap.lastRefreshAttempt = now.Add(-time.Hour)
	iap.refreshMu.Unlock()
	fetchMode.Store(3)
	if got, err := iap.getKey(context.Background(), "good"); err != nil || got.X.Cmp(goodKey.X) != 0 {
		t.Fatalf("expected cached fallback for good key, got err=%v", err)
	}

	// Mode 1 (empty valid set) and Mode 2 (>1 MiB body) fail on fresh verifier.
	iapEmpty := NewIAPVerifier(IAPConfig{Audience: "/a", JWKURL: "https://iap.example.com/jwks"})
	iapEmpty.httpClient = iap.httpClient
	fetchMode.Store(1)
	if err := iapEmpty.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error for empty JWK set")
	}
	fetchMode.Store(2)
	if err := iapEmpty.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error for oversized JWK response")
	}

	// Signer & decodeStrictJSONObject & verifyMAC edges.
	signer, err := NewSigner("r283-signer-secret-0123456789abc")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if signer.verifyMAC("payload", strings.Repeat("A", 64)) {
		t.Fatal("verifyMAC must reject uppercase hex")
	}
	if signer.verifyMAC("payload", "short") {
		t.Fatal("verifyMAC must reject short hex")
	}
	var nilSigner *Signer
	if nilSigner.verifyMAC("payload", strings.Repeat("0", 64)) {
		t.Fatal("nil signer verifyMAC must return false")
	}
	tok := signer.SignPlayerWithTTL("ab12", "p-1", 5*time.Minute)
	if role, pid, ok := signer.VerifyAt(tok, "AB12", time.Now().Add(6*time.Minute)); ok || role != "" || pid != "" {
		t.Fatal("expired player token must fail VerifyAt")
	}
	var dst map[string]any
	for _, badJSON := range []string{
		string([]byte{0xff, 0xfe}),
		`["array"]`,
		`{"a":1,"a":2}`,
		`{"Key":1}`,
		`{"key":1} trailing`,
	} {
		if err := decodeStrictJSONObject([]byte(badJSON), []string{"key"}, &dst); err == nil {
			t.Errorf("decodeStrictJSONObject(%q) expected error", badJSON)
		}
	}
	if err := decodeStrictJSONObject([]byte(`{"key":"ok"}`), []string{"key"}, &dst); err != nil {
		t.Fatalf("decodeStrictJSONObject valid unexpected err: %v", err)
	}
	if !IsTrustedProxyAddr("127.0.0.1:8080") || IsTrustedProxyAddr("203.0.113.5:8080") {
		t.Fatal("IsTrustedProxyAddr mismatch")
	}
	reqHTTPS := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
	reqHTTPS.RemoteAddr = "127.0.0.1:8080"
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	if !IsHTTPS(reqHTTPS) {
		t.Fatal("expected IsHTTPS true from trusted loopback X-Forwarded-Proto")
	}
}

func TestAuthHardenR283ConcurrentOAuthIAPAndSignerRace(t *testing.T) {
	priv := r283ECKey(t)
	now := time.Unix(1_700_000_000, 0)
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []any{r283JWK("k1", &priv.PublicKey, "EC", "P-256", "sig", "ES256")},
	})

	var fetchCalls atomic.Int32
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("host@example.com"),
		JWKURL:      "https://iap.example.com/jwks",
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		fetchCalls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(jwksBody)))}, nil
	})}
	jwtTok := r283SignJWT(t, priv, "k1", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/quiz",
		"email": "host@example.com",
		"exp":   now.Unix() + 600,
		"iat":   now.Unix() - 10,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		CookieKey:    []byte("r283-race-oauth-key-0123456789ab"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	signer, err := NewSigner("r283-race-signer-secret-01234567")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	proxySecret := []byte("r283-race-proxy-secret-012345678")

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := iap.VerifyToken(context.Background(), jwtTok, now); err != nil {
					t.Errorf("VerifyToken err: %v", err)
				}
				sig := SignProxyAssertion(proxySecret, jwtTok, now)
				if !VerifyProxyAssertion(proxySecret, jwtTok, sig, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}

				sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
					AccessToken: "dummy-tok-" + strconv.Itoa(id),
					Email:       "host@example.com",
					ExpiresAt:   now.Unix() + 3600,
				}, oauthAADSession)
				if err != nil {
					t.Errorf("sealJSONWithAAD err: %v", err)
					continue
				}
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if _, ok := oauth.ReadSession(req); !ok {
					t.Errorf("ReadSession failed")
				}
				_ = oauth.redirectURL(req)

				ht := signer.SignHostWithTTL("ROOM1", time.Minute)
				if role, _, ok := signer.VerifyAt(ht, "room1", now); !ok || role != RoleHost {
					t.Errorf("VerifyAt host failed: role=%q ok=%v", role, ok)
				}
				_ = DeriveSubkey(proxySecret, subkeyLabelSessionHMAC)
			}
		}(g)
	}
	wg.Wait()

	if fetchCalls.Load() != 1 {
		t.Fatalf("expected singleflight JWK fetch count = 1, got %d", fetchCalls.Load())
	}
}
