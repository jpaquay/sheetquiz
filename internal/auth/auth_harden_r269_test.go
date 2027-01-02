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
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func r269KeyAndJWK(t *testing.T, kid string) (*ecdsa.PrivateKey, map[string]any) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBuf := make([]byte, 32)
	yBuf := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBuf)
	priv.PublicKey.Y.FillBytes(yBuf)
	return priv, map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(xBuf),
		"y":   base64.RawURLEncoding.EncodeToString(yBuf),
	}
}

func r269SignES256(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	payBytes, _ := json.Marshal(claims)
	signed := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha256.Sum256([]byte(signed))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r269JWKSBytes(t *testing.T, keys ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	return b
}

func TestAuthHardenR269DecodeStrictJSONEscapedKeysAndSkewBounds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     []byte
		wantErr bool
	}{
		{name: "valid_with_trailing_ws", raw: []byte("{\"exp\":100,\"nested\":{\"a\":1,\"a\":2}}  \n")},
		{name: "escaped_duplicate_key", raw: []byte(`{"exp":100,"\u0065xp":200}`), wantErr: true},
		{name: "non_canonical_case", raw: []byte(`{"Exp":100}`), wantErr: true},
		{name: "invalid_utf8", raw: []byte{0x7b, 0xff, 0x7d}, wantErr: true},
		{name: "array_root", raw: []byte(`[1,2,3]`), wantErr: true},
		{name: "unclosed_brace", raw: []byte(`{"exp":100`), wantErr: true},
		{name: "trailing_token", raw: []byte(`{"exp":100} 123`), wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst struct {
				Exp int64 `json:"exp"`
			}
			err := decodeStrictJSONObject(tc.raw, []string{"exp"}, &dst)
			if (err != nil) != tc.wantErr {
				t.Fatalf("decodeStrictJSONObject(%q) err=%v, wantErr=%v", string(tc.raw), err, tc.wantErr)
			}
		})
	}

	if isExpiredWithSkew(math.MinInt64+5, math.MinInt64, 30) {
		t.Fatal("isExpiredWithSkew should guard signed underflow at math.MinInt64")
	}
	if !isExpiredWithSkew(100, 130, 30) {
		t.Fatal("expected exp==now-skew to be expired")
	}
	if isExpiredWithSkew(101, 130, 30) {
		t.Fatal("expected exp==now-skew+1 to be valid")
	}
	if isFutureWithSkew(math.MaxInt64-5, math.MaxInt64, 30) {
		t.Fatal("isFutureWithSkew should guard signed overflow at math.MaxInt64")
	}
	if isFutureWithSkew(130, 100, 30) {
		t.Fatal("expected ts==now+skew to be allowed")
	}
	if !isFutureWithSkew(131, 100, 30) {
		t.Fatal("expected ts==now+skew+1 to be future")
	}
}

func TestAuthHardenR269SignerTTLOverflowUnicodeAndCookieHelpers(t *testing.T) {
	t.Parallel()

	var nilSigner *Signer
	if nilSigner.SignHost("ABCD") != "" || nilSigner.SignHostWithTTL("ABCD", time.Minute) != "" ||
		nilSigner.SignPlayer("ABCD", "p1") != "" || nilSigner.SignPlayerWithTTL("ABCD", "p1", time.Minute) != "" ||
		nilSigner.KeyMaterial() != nil {
		t.Fatal("nil Signer methods must return zero values")
	}
	if _, _, ok := nilSigner.Verify("h|ABCD|1|aa", "ABCD"); ok {
		t.Fatal("nil Signer Verify must return false")
	}

	signer, err := NewSigner("r269-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	baseNow := time.Unix(1_760_000_000, 0).UTC()
	signer.now = func() time.Time { return baseNow }

	// Non-positive TTL falls back to DefaultSessionTTL.
	hostTok := signer.SignHostWithTTL("ab12", 0)
	if hostTok == "" {
		t.Fatal("expected host token for ttl<=0 fallback")
	}
	if role, _, ok := signer.VerifyAt(hostTok, "AB12", baseNow.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
		t.Fatalf("expected valid host token 1s before default expiry, got role=%q ok=%v", role, ok)
	}
	if _, _, ok := signer.VerifyAt(hostTok, "AB12", baseNow.Add(DefaultSessionTTL)); ok {
		t.Fatal("expected host token expired at exact exp timestamp")
	}

	// Valid 292-year max duration produces a non-empty token; negative baseNow yielding exp<=0 fails closed.
	if tok := signer.SignHostWithTTL("ABCD", time.Duration(math.MaxInt64)); tok == "" {
		t.Fatal("expected valid token for max time.Duration TTL from current epoch")
	} else if role, _, ok := signer.VerifyAt(tok, "ABCD", baseNow); !ok || role != RoleHost {
		t.Fatalf("expected max-duration token to verify, got role=%q ok=%v", role, ok)
	}
	signer.now = func() time.Time { return time.Unix(-100, 0).UTC() }
	if tok := signer.SignHostWithTTL("ABCD", time.Second); tok != "" {
		t.Fatalf("expected empty host token when exp<=0, got %q", tok)
	}
	if tok := signer.SignPlayerWithTTL("ABCD", "p1", time.Second); tok != "" {
		t.Fatalf("expected empty player token when exp<=0, got %q", tok)
	}
	signer.now = func() time.Time { return baseNow }

	// Player token with pipe or Cf rune rejected.
	if signer.SignPlayer("ABCD", "p|1") != "" || signer.SignPlayer("ABCD", "p\u200b1") != "" {
		t.Fatal("expected invalid playerID characters to be rejected")
	}

	// Leading-zero and '+' prefixed exp rejected even with valid MAC.
	badExpPayload := "h|ABCD|0" + "1760003600"
	badExpTok := badExpPayload + "|" + signer.macHex(badExpPayload)
	if _, _, ok := signer.VerifyAt(badExpTok, "ABCD", baseNow); ok {
		t.Fatal("leading-zero exp token must be rejected")
	}
	plusExpPayload := "h|ABCD|+1760003600"
	plusExpTok := plusExpPayload + "|" + signer.macHex(plusExpPayload)
	if _, _, ok := signer.VerifyAt(plusExpTok, "ABCD", baseNow); ok {
		t.Fatal("plus-prefixed exp token must be rejected")
	}

	// Unicode folding must never alias ASCII rooms.
	if _, _, ok := signer.VerifyAt(signer.SignHost("ROOMI"), "ROOM\u0131", baseNow); ok {
		t.Fatal("dotless i must not alias ASCII I")
	}
	if _, _, ok := signer.VerifyAt(signer.SignHost("ROOMS"), "ROOM\u017f", baseNow); ok {
		t.Fatal("long s must not alias ASCII S")
	}
	if _, _, ok := signer.VerifyAt(signer.SignHost("BOSS"), "BO\u00df", baseNow); ok {
		t.Fatal("eszett must not alias ASCII SS")
	}

	// Domain separation between KeyMaterial and session/proxy subkeys.
	km := signer.KeyMaterial()
	if len(km) != 32 || string(km) == string(signer.sessionKey) ||
		string(km) == string(DeriveSubkey(signer.secret, subkeyLabelProxyHMAC)) {
		t.Fatal("KeyMaterial must be 32 bytes and domain-separated")
	}

	// IsHTTPS edge cases.
	if IsHTTPS(nil) {
		t.Fatal("IsHTTPS(nil) must be false")
	}
	reqMulti := httptest.NewRequest(http.MethodGet, "http://app.example.test/", nil)
	reqMulti.RemoteAddr = "[::ffff:100.64.0.1]:8080"
	reqMulti.Header.Add("X-Forwarded-Proto", "http")
	reqMulti.Header.Add("X-Forwarded-Proto", "https")
	if IsHTTPS(reqMulti) {
		t.Fatal("IsHTTPS must use first X-Forwarded-Proto header value")
	}
	reqComma := httptest.NewRequest(http.MethodGet, "http://app.example.test/", nil)
	reqComma.RemoteAddr = "[::ffff:100.64.0.1]:8080"
	reqComma.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(reqComma) {
		t.Fatal("expected comma-separated leading https from trusted IPv4-mapped CGNAT proxy")
	}
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://app.example.test/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.9:8080"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(reqUntrusted) {
		t.Fatal("untrusted remote address must ignore X-Forwarded-Proto")
	}

	// Cookie helpers must tolerate nil ResponseWriter and propagate HttpOnly/SameSite/Secure.
	SetHostCookie(nil, reqComma, "tok")
	SetPlayerCookie(nil, reqComma, "tok")
	rec := httptest.NewRecorder()
	SetHostCookie(rec, reqComma, hostTok)
	SetPlayerCookie(rec, reqUntrusted, "ptok")
	cookies := rec.Result().Cookies()
	if len(cookies) != 2 {
		t.Fatalf("expected 2 cookies, got %d", len(cookies))
	}
	if !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || !cookies[0].Secure {
		t.Fatalf("unexpected host cookie flags: %+v", cookies[0])
	}
	if !cookies[1].HttpOnly || cookies[1].SameSite != http.SameSiteLaxMode || cookies[1].Secure {
		t.Fatalf("unexpected player cookie flags: %+v", cookies[1])
	}
}

func TestAuthHardenR269IAPJWKAmbiguityNilGuardsAndCancelRaceFree(t *testing.T) {
	t.Parallel()

	var nilVerifier *IAPVerifier
	if nilVerifier.Required() || nilVerifier.IsAllowedEmail("admin@example.test") || nilVerifier.matchesAudience("aud") {
		t.Fatal("nil IAPVerifier predicates must return false")
	}
	if _, err := nilVerifier.VerifyRequest(context.Background(), nil); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader for nil request, got %v", err)
	}
	if _, err := nilVerifier.VerifyRequest(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected ErrIAPInvalidToken for nil verifier, got %v", err)
	}
	if _, err := nilVerifier.VerifyToken(context.Background(), "a.b.c", time.Now()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected ErrIAPInvalidToken, got %v", err)
	}
	if _, err := nilVerifier.getKey(context.Background(), "k"); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected ErrIAPInvalidToken from nil getKey, got %v", err)
	}
	if err := nilVerifier.refreshKeys(context.Background()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected ErrIAPInvalidToken from nil refreshKeys, got %v", err)
	}
	if err := nilVerifier.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error from nil fetchAndStoreKeys")
	}

	priv1, jwk1 := r269KeyAndJWK(t, "k-dup-same")
	_, jwkConflictA := r269KeyAndJWK(t, "k-dup-conflict")
	_, jwkConflictB := r269KeyAndJWK(t, "k-dup-conflict")
	_, jwkWrongUse := r269KeyAndJWK(t, "k-enc")
	jwkWrongUse["use"] = "enc"
	_, jwkWrongAlg := r269KeyAndJWK(t, "k-alg")
	jwkWrongAlg["alg"] = "RS256"
	_, jwkPadded := r269KeyAndJWK(t, "k-pad")
	jwkPadded["x"] = jwkPadded["x"].(string) + "="
	_, jwkOffCurve := r269KeyAndJWK(t, "k-off")
	jwkOffCurve["y"] = base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3, 4})

	jwksBody := r269JWKSBytes(t, jwk1, jwk1, jwkConflictA, jwkConflictB, jwkConflictA, jwkWrongUse, jwkWrongAlg, jwkPadded, jwkOffCurve)
	var fetches atomic.Int32
	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	var gateOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fetches.Add(1) == 1 {
			gateOnce.Do(func() { close(fetchStarted) })
			<-releaseFetch
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBody)
	}))
	defer srv.Close()

	baseNow := time.Unix(1_760_000_000, 0).UTC()
	proxySecret := []byte("r269-proxy-shared-secret-value")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/r269",
		AdminEmails:       map[string]struct{}{"  ADMIN@EXAMPLE.TEST ": {}, "bad\x00@example.test": {}},
		JWKURL:            srv.URL,
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return baseNow }

	// Pre-canceled context must abort without issuing an HTTP fetch.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := v.refreshKeys(canceledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if fetches.Load() != 0 {
		t.Fatalf("expected 0 fetches on pre-canceled ctx, got %d", fetches.Load())
	}

	// One caller starts refresh; second caller cancels while waiting; in-flight still completes.
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- v.refreshKeys(context.Background())
	}()
	<-fetchStarted

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	go func() {
		waiterErr <- v.refreshKeys(waiterCtx)
	}()
	time.Sleep(15 * time.Millisecond)
	cancelWaiter()
	if err := <-waiterErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected waiter context.Canceled, got %v", err)
	}
	close(releaseFetch)
	if err := <-waitDone; err != nil {
		t.Fatalf("expected leader refreshKeys success, got %v", err)
	}

	// Duplicate identical kid accepted; conflicting/wrong-use/wrong-alg/padded/off-curve evicted.
	tokValid := r269SignES256(t, priv1, "k-dup-same", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/r269",
		"sub":   "sub-r269",
		"email": "admin@example.test",
		"iat":   baseNow.Unix() - 5,
		"exp":   baseNow.Unix() + 300,
	})
	ident, err := v.VerifyToken(context.Background(), tokValid, baseNow)
	if err != nil || !ident.IsAdmin || ident.Email != "admin@example.test" {
		t.Fatalf("expected valid admin identity, got ident=%+v err=%v", ident, err)
	}
	for _, badKid := range []string{"k-dup-conflict", "k-enc", "k-alg", "k-pad", "k-off"} {
		if _, err := v.getKey(context.Background(), badKid); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("expected ErrIAPUnknownKey for %q, got %v", badKid, err)
		}
	}

	// Proxy header edge cases.
	reqOnlyJWT := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOnlyJWT.Header.Set(ProxyIAPAssertionHeader, tokValid)
	if _, err := v.VerifyRequest(context.Background(), reqOnlyJWT); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader when proxy auth missing, got %v", err)
	}
	reqOnlyAuth := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOnlyAuth.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, tokValid, baseNow))
	if _, err := v.VerifyRequest(context.Background(), reqOnlyAuth); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader when proxy jwt missing, got %v", err)
	}
	reqDupProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDupProxy.Header.Add(ProxyIAPAssertionHeader, tokValid)
	reqDupProxy.Header.Add(ProxyIAPAssertionHeader, tokValid)
	reqDupProxy.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, tokValid, baseNow))
	if _, err := v.VerifyRequest(context.Background(), reqDupProxy); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("expected ErrIAPInvalidProxyAuth on duplicate proxy jwt, got %v", err)
	}
	reqDirectWins := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDirectWins.Header.Set(IAPAssertionHeader, tokValid)
	reqDirectWins.Header.Set(ProxyIAPAssertionHeader, "tampered")
	reqDirectWins.Header.Set(ProxyAuthHeader, "invalid")
	if ident, err := v.VerifyRequest(context.Background(), reqDirectWins); err != nil || !ident.IsAdmin {
		t.Fatalf("expected direct IAP header to succeed regardless of proxy headers, got %+v %v", ident, err)
	}
}

func TestAuthHardenR269OAuthHostSanitizeCallbackTTLsAndDisconnect(t *testing.T) {
	t.Parallel()

	// sanitizeHostHeader matrix.
	hostCases := []struct {
		in   string
		want string
	}{
		{"[::1]:8080", "[::1]:8080"},
		{"app.example.test:443", "app.example.test:443"},
		{"a.example.test, b.example.test", "a.example.test"},
		{"app.example.test:0443", ""},
		{"app.example.test:0", ""},
		{"app.example.test:65536", ""},
		{"app.example.test:", ""},
		{"user@app.example.test", ""},
		{"app.example.test/path", ""},
		{"app.example.test;x=1", ""},
		{"app\u200b.example.test", ""},
		{strings.Repeat("a", 254), ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHostHeader(tc.in); got != tc.want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// redirectURL precedence.
	gExplicit, _ := NewGoogleOAuth(GoogleOAuthConfig{RedirectURL: "https://explicit.example.test/cb"})
	if got := gExplicit.redirectURL(httptest.NewRequest(http.MethodGet, "http://other.example.test/", nil)); got != "https://explicit.example.test/cb" {
		t.Fatalf("unexpected explicit redirectURL: %q", got)
	}
	gBase, _ := NewGoogleOAuth(GoogleOAuthConfig{PublicBaseURL: "https://base.example.test///"})
	if got := gBase.redirectURL(nil); got != "https://base.example.test/api/oauth/google/callback" {
		t.Fatalf("unexpected base redirectURL: %q", got)
	}
	gDynamic, _ := NewGoogleOAuth(GoogleOAuthConfig{})
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://real.example.test/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.4:1234"
	reqUntrusted.Header.Set("X-Forwarded-Host", "spoof.example.test")
	if got := gDynamic.redirectURL(reqUntrusted); got != "http://real.example.test/api/oauth/google/callback" {
		t.Fatalf("untrusted remoteAddr must ignore X-Forwarded-Host, got %q", got)
	}
	reqNoHost := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	reqNoHost.Host = ""
	reqNoHost.RemoteAddr = ""
	reqNoHost.Header.Set("X-Forwarded-Host", "fwd.example.test")
	if got := gDynamic.redirectURL(reqNoHost); got != "http://fwd.example.test/api/oauth/google/callback" {
		t.Fatalf("expected X-Forwarded-Host when RemoteAddr empty, got %q", got)
	}
	reqEmpty := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	reqEmpty.Host = ""
	if got := gDynamic.redirectURL(reqEmpty); got != "http://localhost/api/oauth/google/callback" {
		t.Fatalf("expected localhost fallback, got %q", got)
	}

	// HandleStart rejects invalid AuthURL scheme/userinfo.
	for _, badAuth := range []string{"ftp://auth.example.test/o", "https://user@auth.example.test/o"} {
		gb, _ := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid-r269",
			ClientSecret: "csec-r269",
			AuthURL:      badAuth,
		})
		rec := httptest.NewRecorder()
		gb.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500 for AuthURL %q, got %d", badAuth, rec.Code)
		}
	}

	var (
		expiresIn   atomic.Int32
		tokenType   atomic.Value
		emailVerif  atomic.Bool
		revokeCalls atomic.Int32
	)
	expiresIn.Store(60)
	tokenType.Store("Bearer")
	emailVerif.Store(true)

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-r269-dummy",
				"expires_in":   expiresIn.Load(),
				"token_type":   tokenType.Load().(string),
			})
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.test",
				"email_verified": emailVerif.Load(),
			})
		case "/revoke":
			revokeCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSrv.Close()

	baseNow := time.Unix(1_760_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r269",
		ClientSecret: "csec-r269",
		AuthURL:      "https://auth.example.test/authorize?custom=1",
		TokenURL:     mockSrv.URL + "/token",
		UserInfoURL:  mockSrv.URL + "/userinfo",
		RevokeURL:    mockSrv.URL + "/revoke",
		CookieKey:    []byte("r269-oauth-cookie-key-material"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return baseNow }

	// HandleStart preserves unrelated query param and emits PKCE S256.
	startRec := httptest.NewRecorder()
	g.HandleStart(nil).ServeHTTP(startRec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start?return_to=/host", nil))
	if startRec.Code != http.StatusFound || !strings.Contains(startRec.Header().Get("Location"), "custom=1") || !strings.Contains(startRec.Header().Get("Location"), "code_challenge_method=S256") {
		t.Fatalf("unexpected HandleStart response: %d %q", startRec.Code, startRec.Header().Get("Location"))
	}
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing oauth state cookie")
	}
	var savedState oauthStatePayload
	if err := g.openJSONWithAAD(stateCookie.Value, &savedState, oauthAADState); err != nil {
		t.Fatalf("openJSONWithAAD state: %v", err)
	}

	// Wrong AAD (session cookie placed in state slot) must be rejected.
	wrongAAD, _ := g.sealJSONWithAAD(savedState, oauthAADSession)
	reqWrongAAD := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+savedState.State+"&code=abc", nil)
	reqWrongAAD.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: wrongAAD})
	recWrongAAD := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recWrongAAD, reqWrongAAD)
	if !strings.Contains(recWrongAAD.Header().Get("Location"), "oauth_error=invalid_state") {
		t.Fatalf("expected invalid_state for wrong AAD, got %q", recWrongAAD.Header().Get("Location"))
	}

	// Missing code_verifier inside sealed state rejected.
	noVerifier, _ := g.sealJSONWithAAD(oauthStatePayload{State: "s1", ReturnTo: "/host", ExpiresAt: baseNow.Unix() + 60}, oauthAADState)
	reqNoV := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=s1&code=abc", nil)
	reqNoV.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: noVerifier})
	recNoV := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recNoV, reqNoV)
	if !strings.Contains(recNoV.Header().Get("Location"), "oauth_error=invalid_state") {
		t.Fatalf("expected invalid_state for missing verifier, got %q", recNoV.Header().Get("Location"))
	}

	// Duplicate code param & oversized code & unsafe error param.
	for _, tc := range []struct {
		query string
		want  string
	}{
		{"state=" + savedState.State + "&code=a&code=b", "oauth_error=invalid_code"},
		{"state=" + savedState.State + "&code=" + strings.Repeat("x", maxOAuthCodeLen+1), "oauth_error=invalid_code"},
		{"state=" + savedState.State + "&error=bad<script>", "oauth_error=oauth_error"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?"+tc.query, nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		g.HandleCallback(nil).ServeHTTP(rec, req)
		if !strings.Contains(rec.Header().Get("Location"), tc.want) {
			t.Fatalf("query %q: got %q, want substring %q", tc.query, rec.Header().Get("Location"), tc.want)
		}
	}

	// TTL normalization: 60 -> 3600, 61 -> 61, 999999 -> 86400.
	for _, tc := range []struct {
		in   int32
		want int
	}{
		{60, 3600},
		{61, 61},
		{999999, maxOAuthSessionTTL},
	} {
		expiresIn.Store(tc.in)
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+savedState.State+"&code=ok-code", nil)
		req.AddCookie(stateCookie)
		rec := httptest.NewRecorder()
		g.HandleCallback(nil).ServeHTTP(rec, req)
		if !strings.Contains(rec.Header().Get("Location"), "oauth=connected") {
			t.Fatalf("expires_in=%d: unexpected redirect %q", tc.in, rec.Header().Get("Location"))
		}
		var sessCookie *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				sessCookie = c
			}
		}
		if sessCookie == nil || sessCookie.MaxAge != tc.want {
			t.Fatalf("expires_in=%d: got cookie %+v, want MaxAge=%d", tc.in, sessCookie, tc.want)
		}
	}

	// Unsupported token_type fails exchangeCode.
	tokenType.Store("MAC")
	if _, err := g.exchangeCode(context.Background(), "c", "http://localhost/cb", "v"); err == nil {
		t.Fatal("expected error for unsupported token_type MAC")
	}
	tokenType.Store("Bearer")

	// Unverified email fails fetchUserEmail.
	emailVerif.Store(false)
	if _, err := g.fetchUserEmail(context.Background(), "tok-r269-dummy"); err == nil {
		t.Fatal("expected error for unverified email")
	}
	emailVerif.Store(true)

	// HandleDisconnect with state cookie swapped into session slot clears cookie without revoking.
	reqSwap := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	reqSwap.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: stateCookie.Value})
	recSwap := httptest.NewRecorder()
	g.HandleDisconnect().ServeHTTP(recSwap, reqSwap)
	if recSwap.Code != http.StatusOK || revokeCalls.Load() != 0 {
		t.Fatalf("expected 200 and 0 revoke calls on wrong-AAD cookie, got %d revokes=%d", recSwap.Code, revokeCalls.Load())
	}

	// HandleDisconnect with valid session revokes token once.
	validSess, _ := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "tok-r269-revoke",
		ExpiresAt:   baseNow.Unix() - 10, // even expired session should revoke token on disconnect
	}, oauthAADSession)
	reqDisc := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	reqDisc.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: validSess})
	recDisc := httptest.NewRecorder()
	g.HandleDisconnect().ServeHTTP(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK || revokeCalls.Load() != 1 || !strings.Contains(recDisc.Body.String(), `"connected":false`) {
		t.Fatalf("unexpected disconnect result: code=%d revokes=%d body=%q", recDisc.Code, revokeCalls.Load(), recDisc.Body.String())
	}
}

func TestAuthHardenR269ConcurrentSignerIAPAndOAuthRace(t *testing.T) {
	t.Parallel()

	priv, jwk := r269KeyAndJWK(t, "k-r269-race")
	jwksBody := r269JWKSBytes(t, jwk)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(jwksBody)
		case "/revoke":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	signer, err := NewSigner("r269-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	baseNow := time.Now().UTC()
	iap := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/9/apps/r269",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            srv.URL + "/jwks",
		ProxySharedSecret: signer.KeyMaterial(),
	})
	tok := r269SignES256(t, priv, "k-r269-race", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/9/apps/r269",
		"sub":   "sub-race",
		"email": "admin@example.test",
		"iat":   baseNow.Unix() - 5,
		"exp":   baseNow.Unix() + 300,
	})
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r269",
		ClientSecret: "csec-r269",
		AuthURL:      "https://auth.example.test/o",
		RevokeURL:    srv.URL + "/revoke",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	sessCookieVal, _ := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "admin@example.test",
		AccessToken: "tok-r269-race",
		ExpiresAt:   baseNow.Unix() + 300,
	}, oauthAADSession)

	var wg sync.WaitGroup
	for gIdx := 0; gIdx < 8; gIdx++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				hTok := signer.SignHost("RM26")
				if _, _, ok := signer.Verify(hTok, "RM26"); !ok {
					t.Errorf("host token verify failed in goroutine %d", id)
				}
				pTok := signer.SignPlayer("RM26", "p1")
				if _, pid, ok := signer.Verify(pTok, "RM26"); !ok || pid != "p1" {
					t.Errorf("player token verify failed in goroutine %d", id)
				}

				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(ProxyIAPAssertionHeader, tok)
				req.Header.Set(ProxyAuthHeader, SignProxyAssertion(signer.KeyMaterial(), tok, time.Now().UTC()))
				if _, err := iap.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("IAP VerifyRequest failed in goroutine %d: %v", id, err)
				}

				sRec := httptest.NewRecorder()
				oauth.HandleStart(nil).ServeHTTP(sRec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
				if sRec.Code != http.StatusFound {
					t.Errorf("HandleStart status=%d", sRec.Code)
				}

				rReq := httptest.NewRequest(http.MethodGet, "/", nil)
				rReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sessCookieVal})
				if _, ok := oauth.ReadSession(rReq); !ok {
					t.Errorf("ReadSession failed in goroutine %d", id)
				}
			}
		}(gIdx)
	}
	wg.Wait()
}
