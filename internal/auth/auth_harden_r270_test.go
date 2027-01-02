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
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signRawIAPParts(t *testing.T, priv *ecdsa.PrivateKey, headerJSON, claimsJSON []byte) string {
	t.Helper()
	input := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func newStaticJWKServer(t *testing.T, kid string, pub *ecdsa.PublicKey) *httptest.Server {
	t.Helper()
	jwk := map[string]any{
		"keys": []map[string]string{
			{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(pub.X.Bytes()),
				"y":   base64.RawURLEncoding.EncodeToString(pub.Y.Bytes()),
			},
		},
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwk)
	}))
}

func TestAuthHardenR270JWTHeaderClaimsAndSkewExactBoundaries(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	kid128 := strings.Repeat("k", maxIAPKidLen)
	jwkSrv := newStaticJWKServer(t, kid128, &priv.PublicKey)
	defer jwkSrv.Close()

	baseNow := time.Unix(1800000000, 0).UTC()
	unixNow := baseNow.Unix()
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/12345/global/backendServices/999",
		AdminEmails: ParseAdminEmails("admin@example.test, kelvin@example.test"),
		JWKURL:      jwkSrv.URL,
	})
	v.now = func() time.Time { return baseNow }

	// Overflow-safe skew helpers at int64 extremes.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64, 30) {
		t.Fatal("isExpiredWithSkew must not underflow at MinInt64")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64, 30) {
		t.Fatal("isFutureWithSkew must not overflow at MaxInt64")
	}
	if !isExpiredWithSkew(unixNow-30, unixNow, 30) || isExpiredWithSkew(unixNow-29, unixNow, 30) {
		t.Fatal("isExpiredWithSkew boundary mismatch at 30s")
	}
	if isFutureWithSkew(unixNow+30, unixNow, 30) || !isFutureWithSkew(unixNow+31, unixNow, 30) {
		t.Fatal("isFutureWithSkew boundary mismatch at 30s")
	}

	makeClaims := func(overrides map[string]any) map[string]any {
		m := map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/12345/global/backendServices/999",
			"sub":   "accounts.google.com:user-1",
			"email": "ADMIN@EXAMPLE.TEST",
			"iat":   unixNow - 60,
			"exp":   unixNow + 60,
		}
		for k, val := range overrides {
			m[k] = val
		}
		return m
	}

	// Exact maxIAPKidLen accepted; uppercase ASCII email normalized.
	tokOK := signTestIAPJWT(t, priv, kid128, makeClaims(nil))
	ident, err := v.VerifyToken(context.Background(), tokOK, baseNow)
	if err != nil || !ident.IsAdmin || ident.Email != "admin@example.test" {
		t.Fatalf("valid exact-128 kid failed: ident=%+v err=%v", ident, err)
	}

	// Exact exp/iat/nbf boundaries.
	boundaryCases := []struct {
		name    string
		claims  map[string]any
		wantErr error
	}{
		{"exp_at_minus_30_rejected", makeClaims(map[string]any{"exp": unixNow - 30}), ErrIAPInvalidToken},
		{"exp_at_minus_29_accepted", makeClaims(map[string]any{"exp": unixNow - 29}), nil},
		{"iat_at_plus_30_accepted", makeClaims(map[string]any{"iat": unixNow + 30, "exp": unixNow + 90}), nil},
		{"iat_at_plus_31_rejected", makeClaims(map[string]any{"iat": unixNow + 31, "exp": unixNow + 90}), ErrIAPInvalidToken},
		{"nbf_at_plus_30_accepted", makeClaims(map[string]any{"nbf": unixNow + 30, "exp": unixNow + 90}), nil},
		{"nbf_at_plus_31_rejected", makeClaims(map[string]any{"nbf": unixNow + 31, "exp": unixNow + 90}), ErrIAPInvalidToken},
		{"nbf_eq_exp_rejected", makeClaims(map[string]any{"nbf": unixNow + 60, "exp": unixNow + 60}), ErrIAPInvalidToken},
		{"nbf_negative_rejected", makeClaims(map[string]any{"nbf": -1}), ErrIAPInvalidToken},
		{"exp_eq_iat_rejected", makeClaims(map[string]any{"iat": unixNow, "exp": unixNow}), ErrIAPInvalidToken},
		{"trailing_nbsp_email_rejected", makeClaims(map[string]any{"email": "admin@example.test\u00a0"}), ErrIAPInvalidToken},
		{"kelvin_sign_no_alias", makeClaims(map[string]any{"email": "\u212aelvin@example.test"}), ErrIAPUnauthorized},
	}
	for _, tc := range boundaryCases {
		tok := signTestIAPJWT(t, priv, kid128, tc.claims)
		_, err := v.VerifyToken(context.Background(), tok, baseNow)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: got err=%v, want %v", tc.name, err, tc.wantErr)
		}
	}

	// Header rejections: crit, alg=RS256, kid > maxIAPKidLen, kid with Cf rune, dup header key.
	badHeaders := [][]byte{
		[]byte(fmt.Sprintf(`{"alg":"ES256","kid":"%s","crit":["exp"]}`, kid128)),
		[]byte(fmt.Sprintf(`{"alg":"RS256","kid":"%s"}`, kid128)),
		[]byte(fmt.Sprintf(`{"alg":"ES256","kid":"%s"}`, kid128+"x")),
		[]byte(`{"alg":"ES256","kid":"bad\u200bkid"}`),
		[]byte(fmt.Sprintf(`{"alg":"ES256","kid":"%s","alg":"ES256"}`, kid128)),
	}
	claimsBytes, _ := json.Marshal(makeClaims(nil))
	for i, hdr := range badHeaders {
		tok := signRawIAPParts(t, priv, hdr, claimsBytes)
		if _, err := v.VerifyToken(context.Background(), tok, baseNow); !errors.Is(err, ErrIAPInvalidToken) {
			t.Errorf("badHeader[%d]: got err=%v, want ErrIAPInvalidToken", i, err)
		}
	}

	// Oversized token and non-64-byte / padded signature rejected.
	if _, err := v.VerifyToken(context.Background(), strings.Repeat("a", maxIAPTokenLen+1), baseNow); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatal("oversized token must fail")
	}
	parts := strings.Split(tokOK, ".")
	if _, err := v.VerifyToken(context.Background(), parts[0]+"."+parts[1]+"."+parts[2]+"=", baseNow); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatal("padded base64url signature must fail")
	}
	shortSig := base64.RawURLEncoding.EncodeToString(make([]byte, 63))
	if _, err := v.VerifyToken(context.Background(), parts[0]+"."+parts[1]+"."+shortSig, baseNow); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatal("63-byte signature must fail")
	}
}

func TestAuthHardenR270ProxyAssertionBoundsAndSubkeyIsolation(t *testing.T) {
	t.Parallel()

	secret := []byte("dummy-r270-master-secret-value-0123")
	now := time.Unix(1800000000, 0).UTC()
	const sampleJWT = "hdr.pay.sig"

	if SignProxyAssertion(nil, sampleJWT, now) != "" {
		t.Fatal("empty secret must fail SignProxyAssertion")
	}
	if VerifyProxyAssertion(nil, sampleJWT, "1.aa", now) {
		t.Fatal("empty secret must fail VerifyProxyAssertion")
	}
	if SignProxyAssertion(secret, sampleJWT, time.Unix(0, 0)) != "" {
		t.Fatal("epoch 0 timestamp must fail SignProxyAssertion")
	}
	if SignProxyAssertion(secret, "bad jwt", now) != "" {
		t.Fatal("whitespace in JWT must fail SignProxyAssertion")
	}
	if SignProxyAssertion(secret, strings.Repeat("x", maxIAPTokenLen+1), now) != "" {
		t.Fatal("oversized JWT must fail SignProxyAssertion")
	}

	// Exact +-60s skew boundaries.
	sigNow := SignProxyAssertion(secret, sampleJWT, now)
	if !VerifyProxyAssertion(secret, sampleJWT, sigNow, now.Add(60*time.Second)) {
		t.Fatal("+60s skew must be accepted")
	}
	if VerifyProxyAssertion(secret, sampleJWT, sigNow, now.Add(61*time.Second)) {
		t.Fatal("+61s skew must be rejected")
	}
	if !VerifyProxyAssertion(secret, sampleJWT, sigNow, now.Add(-60*time.Second)) {
		t.Fatal("-60s skew must be accepted")
	}
	if VerifyProxyAssertion(secret, sampleJWT, sigNow, now.Add(-61*time.Second)) {
		t.Fatal("-61s skew must be rejected")
	}

	// Non-canonical timestamp and uppercase hex MAC rejected.
	ts, mac, _ := strings.Cut(sigNow, ".")
	for _, bad := range []string{
		"0" + ts + "." + mac,
		"+" + ts + "." + mac,
		ts + "." + strings.ToUpper(mac),
		ts + "." + mac[:62],
		strings.Repeat("x", maxProxyAuthLen+1),
	} {
		if VerifyProxyAssertion(secret, sampleJWT, bad, now) {
			t.Errorf("malformed proxyAuth %q must be rejected", bad)
		}
	}

	// Subkey isolation: KeyMaterial / session subkey / OAuth subkey must not verify proxy assertions.
	signer, err := NewSigner(string(secret))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if VerifyProxyAssertion(signer.KeyMaterial(), sampleJWT, sigNow, now) {
		t.Fatal("KeyMaterial must not alias proxy HMAC subkey")
	}
	if verifyProxyAssertionWithKey(DeriveSubkey(secret, subkeyLabelSessionHMAC), sampleJWT, sigNow, now) {
		t.Fatal("session subkey must not verify proxy assertion")
	}
	if verifyProxyAssertionWithKey(DeriveSubkey(secret, subkeyLabelOAuthAESGCM), sampleJWT, sigNow, now) {
		t.Fatal("oauth subkey must not verify proxy assertion")
	}

	// VerifyRequest header precedence and missing pair fail-closed.
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwkSrv := newStaticJWKServer(t, "k1", &priv.PublicKey)
	defer jwkSrv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-1",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }
	validJWT := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss": iapIssuer, "aud": "aud-1", "sub": "s1", "email": "admin@example.test",
		"iat": now.Unix() - 10, "exp": now.Unix() + 60,
	})

	// Only ProxyIAPAssertionHeader without ProxyAuthHeader -> ErrIAPMissingHeader.
	rHalf := httptest.NewRequest(http.MethodGet, "/", nil)
	rHalf.Header.Set(ProxyIAPAssertionHeader, validJWT)
	if _, err := v.VerifyRequest(context.Background(), rHalf); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("half proxy pair got err=%v, want ErrIAPMissingHeader", err)
	}

	// Duplicate IAPAssertionHeader -> ErrIAPInvalidToken.
	rDup := httptest.NewRequest(http.MethodGet, "/", nil)
	rDup.Header.Add(IAPAssertionHeader, validJWT)
	rDup.Header.Add(IAPAssertionHeader, validJWT)
	if _, err := v.VerifyRequest(context.Background(), rDup); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("dup IAP header got err=%v, want ErrIAPInvalidToken", err)
	}

	// Duplicate ProxyAuthHeader -> ErrIAPInvalidProxyAuth.
	validSig := SignProxyAssertion(secret, validJWT, now)
	rDupProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	rDupProxy.Header.Set(ProxyIAPAssertionHeader, validJWT)
	rDupProxy.Header.Add(ProxyAuthHeader, validSig)
	rDupProxy.Header.Add(ProxyAuthHeader, validSig)
	if _, err := v.VerifyRequest(context.Background(), rDupProxy); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("dup proxy auth got err=%v, want ErrIAPInvalidProxyAuth", err)
	}

	// Whitespace-only direct header falls through to valid proxy pair.
	rSpaceFallback := httptest.NewRequest(http.MethodGet, "/", nil)
	rSpaceFallback.Header.Set(IAPAssertionHeader, "   ")
	rSpaceFallback.Header.Set(ProxyIAPAssertionHeader, validJWT)
	rSpaceFallback.Header.Set(ProxyAuthHeader, validSig)
	if ident, err := v.VerifyRequest(context.Background(), rSpaceFallback); err != nil || !ident.IsAdmin {
		t.Fatalf("whitespace fallback failed: ident=%+v err=%v", ident, err)
	}
}

func TestAuthHardenR270OAuthPKCEStateBoundsAndCookieTampering(t *testing.T) {
	t.Parallel()

	var tokRespBody atomic.Value
	tokRespBody.Store(`{"access_token":"tok-1","expires_in":3600,"token_type":"Bearer"}`)
	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(tokRespBody.Load().(string)))
	}))
	defer tokSrv.Close()

	baseNow := time.Unix(1800000000, 0).UTC()
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id",
		ClientSecret: "dummy-client-secret",
		TokenURL:     tokSrv.URL,
		CookieKey:    []byte("dummy-r270-oauth-master-key-bytes"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return baseNow }

	// exchangeCode bounds & strict JSON rejections.
	badBodies := []string{
		strings.Repeat(" ", (1<<20)+1),
		`{"access_token":"","expires_in":3600}`,
		fmt.Sprintf(`{"access_token":"%s","expires_in":3600}`, strings.Repeat("a", maxOAuthAccessTokenLen+1)),
		`{"access_token":"bad tok","expires_in":3600}`,
		fmt.Sprintf(`{"access_token":"ok","id_token":"%s"}`, strings.Repeat("a", maxOAuthIDTokenLen+1)),
		`{"access_token":"ok","access_token":"dup"}`,
		`{"Access_Token":"ok"}`,
	}
	for i, body := range badBodies {
		tokRespBody.Store(body)
		if _, err := oauth.exchangeCode(context.Background(), "code-1", "https://quiz.example.test/cb", "ver-1"); err == nil {
			t.Errorf("badBodies[%d] should fail exchangeCode", i)
		}
	}

	// verifyIDTokenNonce edge cases.
	makeIDTok := func(payload []byte) string {
		return "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".c2ln"
	}
	if err := verifyIDTokenNonce(makeIDTok([]byte(`{"nonce":"n1"}`)), "n1"); err != nil {
		t.Fatalf("valid nonce rejected: %v", err)
	}
	for _, tc := range []struct {
		tok   string
		nonce string
	}{
		{makeIDTok([]byte(`{"nonce":"n1"}`)), ""},
		{"two.parts", "n1"},
		{"a..c", "n1"},
		{"a.b.", "n1"},
		{"a.b.c.d", "n1"},
		{makeIDTok([]byte(`{"nonce":"n1","nonce":"n1"}`)), "n1"},
		{makeIDTok([]byte(`{"nonce":"wrong"}`)), "n1"},
		{makeIDTok([]byte(`{"nonce":"n1\u200b"}`)), "n1\u200b"},
		{strings.Repeat("x", maxOAuthIDTokenLen+1), "n1"},
	} {
		if err := verifyIDTokenNonce(tc.tok, tc.nonce); err == nil {
			t.Errorf("verifyIDTokenNonce(%q, %q) should fail", tc.tok, tc.nonce)
		}
	}

	// ReadSession boundary (ExpiresAt == now+30 rejected, now+31 accepted) and tampering checks.
	for _, tc := range []struct {
		name string
		sess GoogleOAuthSession
		want bool
	}{
		{"exp_plus_30_rejected", GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 30}, false},
		{"exp_plus_31_accepted", GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 31}, true},
		{"bad_email_double_at", GoogleOAuthSession{Email: "a@b@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 100}, false},
		{"bad_email_len", GoogleOAuthSession{Email: strings.Repeat("a", 245) + "@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 100}, false},
		{"unsafe_access_tok", GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok\n1", ExpiresAt: baseNow.Unix() + 100}, false},
	} {
		sealed, err := oauth.sealJSONWithAAD(tc.sess, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
		_, ok := oauth.ReadSession(req)
		if ok != tc.want {
			t.Errorf("%s: ReadSession ok=%v, want %v", tc.name, ok, tc.want)
		}
	}

	// Cross-AAD, truncated, oversized, whitespace, and bit-flipped cookies rejected.
	stateSealed, _ := oauth.sealJSONWithAAD(GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 100}, oauthAADState)
	sessSealed, _ := oauth.sealJSONWithAAD(GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok-1", ExpiresAt: baseNow.Unix() + 100}, oauthAADSession)
	rawBytes, _ := base64.RawURLEncoding.DecodeString(sessSealed)
	rawBytes[len(rawBytes)-1] ^= 0x01
	flipped := base64.RawURLEncoding.EncodeToString(rawBytes)
	for _, badCookie := range []string{
		stateSealed,
		flipped,
		base64.RawURLEncoding.EncodeToString([]byte("short")),
		sessSealed[:len(sessSealed)-2] + " \n",
		strings.Repeat("a", maxOAuthCookieLen+1),
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: badCookie})
		if _, ok := oauth.ReadSession(req); ok {
			t.Errorf("tampered cookie %q must be rejected", badCookie[:min(12, len(badCookie))])
		}
	}

	// HandleCallback clears state cookie and sets security headers on every failure path.
	cb := oauth.HandleCallback(nil)
	expState, _ := oauth.sealJSONWithAAD(oauthStatePayload{
		State: "st-1", CodeVerifier: "cv-1", ReturnTo: "/host", ExpiresAt: baseNow.Unix(),
	}, oauthAADState)
	cbCases := []struct {
		name    string
		query   string
		cookie  string
		wantSub string
	}{
		{"missing_cookie", "?state=st-1&code=c", "", "oauth_error=missing_state"},
		{"expired_state", "?state=st-1&code=c", expState, "/host?oauth_error=state_expired"},
	}
	for _, tc := range cbCases {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback"+tc.query, nil)
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: tc.cookie})
		}
		rec := httptest.NewRecorder()
		cb.ServeHTTP(rec, req)
		if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: missing security headers", tc.name)
		}
		if !strings.Contains(rec.Header().Get("Location"), tc.wantSub) {
			t.Errorf("%s: Location=%q, want substring %q", tc.name, rec.Header().Get("Location"), tc.wantSub)
		}
		cleared := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName && c.MaxAge == -1 {
				cleared = true
			}
		}
		if !cleared {
			t.Errorf("%s: state cookie was not cleared", tc.name)
		}
	}

	// Helper bounds.
	if got := sanitizeOAuthError("bad error!"); got != "oauth_error" {
		t.Fatalf("sanitizeOAuthError = %q", got)
	}
	if got := sanitizeReturnTo("https://evil.example/host"); got != "/" {
		t.Fatalf("sanitizeReturnTo = %q", got)
	}
	if _, err := randomURLToken(0); err == nil {
		t.Fatal("randomURLToken(0) should fail")
	}
}

func TestAuthHardenR270ConcurrentIAPRotationOAuthAndSignerRace(t *testing.T) {
	t.Parallel()

	priv1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	priv2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	var active atomic.Int32
	active.Store(1)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		k, kid := &priv1.PublicKey, "kid-1"
		if active.Load() == 2 {
			k, kid = &priv2.PublicKey, "kid-2"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": kid, "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
				"x": base64.RawURLEncoding.EncodeToString(k.X.Bytes()),
				"y": base64.RawURLEncoding.EncodeToString(k.Y.Bytes()),
			}},
		})
	}))
	defer jwkSrv.Close()

	now := time.Unix(1800000000, 0).UTC()
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud-race",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      jwkSrv.URL,
	})
	v.refreshCooldown = 0
	v.now = func() time.Time { return now }

	tok1 := signTestIAPJWT(t, priv1, "kid-1", map[string]any{
		"iss": iapIssuer, "aud": "aud-race", "sub": "s1", "email": "admin@example.test",
		"iat": now.Unix() - 5, "exp": now.Unix() + 120,
	})
	tok2 := signTestIAPJWT(t, priv2, "kid-2", map[string]any{
		"iss": iapIssuer, "aud": "aud-race", "sub": "s1", "email": "admin@example.test",
		"iat": now.Unix() - 5, "exp": now.Unix() + 120,
	})

	signer, _ := NewSigner("dummy-r270-race-signer-key")
	oauth, _ := NewGoogleOAuth(GoogleOAuthConfig{ClientID: "c", ClientSecret: "s", CookieKey: signer.KeyMaterial()})
	oauth.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				if (id+i)%5 == 0 {
					active.Store(int32((i % 2) + 1))
				}
				tok := tok1
				if i%2 == 1 {
					tok = tok2
				}
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(IAPAssertionHeader, tok)
				_, _ = v.VerifyRequest(context.Background(), req)

				ht := signer.SignHostWithTTL(fmt.Sprintf("RM%d%d", id, i), time.Minute)
				if _, _, ok := signer.VerifyAt(ht, fmt.Sprintf("RM%d%d", id, i), now); !ok && ht == "" {
					t.Errorf("SignHostWithTTL returned empty")
				}

				sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
					Email: "admin@example.test", AccessToken: "tok-race", ExpiresAt: now.Unix() + 120,
				}, oauthAADSession)
				if err == nil {
					oreq := httptest.NewRequest(http.MethodGet, "/", nil)
					oreq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
					if _, ok := oauth.ReadSession(oreq); !ok {
						t.Errorf("ReadSession failed for freshly sealed session")
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
