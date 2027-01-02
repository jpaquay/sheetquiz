package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r246RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r246RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r246SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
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
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r246JWKMap(kid string, pub *ecdsa.PublicKey) map[string]any {
	xb := make([]byte, 32)
	yb := make([]byte, 32)
	pub.X.FillBytes(xb)
	pub.Y.FillBytes(yb)
	return map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(xb),
		"y":   base64.RawURLEncoding.EncodeToString(yb),
	}
}

func TestAuthHardenR246SessionAndProxyAddrBoundaries(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	signer, err := NewSigner("r246-generic-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }

	var nilSigner *Signer
	if nilSigner.SignHost("AB12") != "" || nilSigner.SignPlayer("AB12", "p1") != "" || nilSigner.KeyMaterial() != nil {
		t.Fatalf("expected empty/nil results from nil signer")
	}
	if _, _, ok := nilSigner.Verify("x", "AB12"); ok {
		t.Fatalf("expected Verify false on nil signer")
	}

	preEpoch, err := NewSigner("r246-pre-epoch-secret")
	if err != nil {
		t.Fatalf("NewSigner preEpoch: %v", err)
	}
	preEpoch.now = func() time.Time { return time.Unix(0, 0).UTC() }
	if preEpoch.SignHostWithTTL("AB12", -10*time.Second) == "" {
		t.Fatalf("expected negative TTL to fall back to DefaultSessionTTL")
	}
	preEpoch.now = func() time.Time { return time.Unix(-90000, 0).UTC() }
	if preEpoch.SignHostWithTTL("AB12", time.Second) != "" || preEpoch.SignPlayerWithTTL("AB12", "p1", time.Second) != "" {
		t.Fatalf("expected empty token when computed exp <= 0")
	}

	// Token length boundary (512 vs 513).
	room := "ROOMR246"
	baseTok := signer.SignPlayerWithTTL(room, "p1", time.Minute)
	if baseTok == "" {
		t.Fatalf("expected valid player token")
	}
	exactPID := "p1" + strings.Repeat("a", maxSessionTokenLen-len(baseTok))
	exactTok := signer.SignPlayerWithTTL(room, exactPID, time.Minute)
	if len(exactTok) != maxSessionTokenLen {
		t.Fatalf("expected exact token length %d, got %d", maxSessionTokenLen, len(exactTok))
	}
	if role, pid, ok := signer.VerifyAt(exactTok, "roomr246", now); !ok || role != RolePlayer || pid != exactPID {
		t.Fatalf("expected exact max-len token to verify, got (%q,%q,%v)", role, pid, ok)
	}
	if role, pid, ok := signer.VerifyAt("  "+baseTok+"  ", "roomr246", now); !ok || role != RolePlayer || pid != "p1" {
		t.Fatalf("expected trimmed token within maxSessionTokenLen to verify, got (%q,%q,%v)", role, pid, ok)
	}
	if _, _, ok := signer.VerifyAt(" "+exactTok+" ", "roomr246", now); ok {
		t.Fatalf("expected pre-trim over-length token to fail verification")
	}
	if signer.SignPlayerWithTTL(room, exactPID+"b", time.Minute) != "" {
		t.Fatalf("expected overlong token signing to fail")
	}
	if _, _, ok := signer.VerifyAt(exactTok+"x", room, now); ok {
		t.Fatalf("expected overlong token verify to fail")
	}

	// Unicode casing must not alias ASCII rooms.
	for _, tc := range [][2]string{
		{"IROOM", "\u0131room"},
		{"IROOM", "\u0130room"},
		{"SSROOM", "\u00dfroom"},
		{"SROOM", "\u017froom"},
	} {
		if _, _, ok := signer.VerifyAt(signer.SignHost(tc[0]), tc[1], now); ok {
			t.Fatalf("room %q must not alias %q", tc[1], tc[0])
		}
	}

	// Exp boundary and uppercase MAC rejection.
	expTok := signer.SignHostWithTTL("EXPT", 10*time.Second)
	if _, _, ok := signer.VerifyAt(expTok, "EXPT", now.Add(9*time.Second)); !ok {
		t.Fatalf("expected token valid at exp-1s")
	}
	if _, _, ok := signer.VerifyAt(expTok, "EXPT", now.Add(10*time.Second)); ok {
		t.Fatalf("expected token invalid at exp")
	}
	sep := strings.LastIndexByte(expTok, '|') + 1
	if _, _, ok := signer.VerifyAt(expTok[:sep]+strings.ToUpper(expTok[sep:]), "EXPT", now); ok {
		t.Fatalf("expected uppercase hex MAC rejected")
	}

	// SetHostCookie / SetPlayerCookie with nil writer / nil request.
	SetHostCookie(nil, nil, "tok")
	SetPlayerCookie(nil, nil, "tok")
	rec := httptest.NewRecorder()
	SetHostCookie(rec, nil, "host-tok")
	SetPlayerCookie(rec, nil, "player-tok")
	for _, c := range rec.Result().Cookies() {
		if c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("unexpected cookie attributes: %+v", c)
		}
	}

	// IsTrustedProxyAddr boundaries (no LAN IP literals).
	privAddr := net.IPv4(10, 20, 30, 40).String()
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"[::1]:8080", true},
		{"::ffff:127.0.0.1", true},
		{"::ffff:100.64.0.1", true},
		{"::ffff:198.51.100.1", false},
		{privAddr + ":443", true},
		{"100.63.255.255:80", false},
		{"100.64.0.0:80", true},
		{"100.127.255.255:80", true},
		{"100.128.0.0:80", false},
		{"169.254.1.1", true},
		{"fe80::1", true},
		{"203.0.113.9:8080", false},
		{"not-an-ip:80", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}

	// IsHTTPS proxy header precedence.
	reqHTTPS := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	reqHTTPS.RemoteAddr = "127.0.0.1:1234"
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(reqHTTPS) {
		t.Fatalf("expected first proto https trusted from loopback")
	}
	reqHTTPS.Header.Set("X-Forwarded-Proto", "http, https")
	if IsHTTPS(reqHTTPS) {
		t.Fatalf("expected first proto http to return false")
	}
	reqHTTPS.RemoteAddr = "198.51.100.42:1234"
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(reqHTTPS) {
		t.Fatalf("expected untrusted remote addr to ignore X-Forwarded-Proto")
	}
	reqHTTPS.RemoteAddr = ""
	if !IsHTTPS(reqHTTPS) {
		t.Fatalf("expected empty remote addr to trust X-Forwarded-Proto")
	}

	// decodeStrictJSONObject edge cases.
	var dst map[string]any
	for _, bad := range [][]byte{
		{0xff, 0xfe},
		[]byte(`[]`),
		[]byte(`{"a":1}{}`),
		[]byte(`{"a":1,"a":2}`),
		[]byte(`{"A":1}`),
	} {
		if err := decodeStrictJSONObject(bad, []string{"a"}, &dst); err == nil {
			t.Errorf("expected decodeStrictJSONObject error for %q", string(bad))
		}
	}
	if err := decodeStrictJSONObject([]byte(`{"a":1,"nested":{"a":2},"Extra":3}`), []string{"a"}, &dst); err != nil {
		t.Fatalf("expected nested duplicate and unknown mixed-case key accepted: %v", err)
	}
}

func TestAuthHardenR246IAPVerifierEdgesAndRefreshPanic(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	priv1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key1: %v", err)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key2: %v", err)
	}
	secret := []byte("r246-iap-proxy-secret")

	// SignProxyAssertion / VerifyProxyAssertion boundaries.
	if SignProxyAssertion(nil, "a.b.c", now) != "" ||
		SignProxyAssertion(secret, "a.b.c", time.Unix(0, 0)) != "" ||
		SignProxyAssertion(secret, "a b.c", now) != "" ||
		SignProxyAssertion(secret, strings.Repeat("a", maxIAPTokenLen+1), now) != "" {
		t.Fatalf("expected empty assertion on invalid inputs")
	}
	pa := SignProxyAssertion(secret, "hdr.pay.sig", now)
	if !VerifyProxyAssertion(secret, "hdr.pay.sig", pa, now.Add(60*time.Second)) ||
		!VerifyProxyAssertion(secret, "hdr.pay.sig", pa, now.Add(-60*time.Second)) {
		t.Fatalf("expected +-60s skew accepted")
	}
	if VerifyProxyAssertion(secret, "hdr.pay.sig", pa, now.Add(61*time.Second)) ||
		VerifyProxyAssertion(secret, "hdr.pay.sig", pa, now.Add(-61*time.Second)) ||
		VerifyProxyAssertion(secret, "hdr.pay.sig", "0"+pa, now) ||
		VerifyProxyAssertion(secret, "hdr.pay.sig", strings.ToUpper(pa), now) {
		t.Fatalf("expected invalid skew/leading-zero/uppercase proxy assertions rejected")
	}

	// JWK set exercising duplicate-identical, ambiguous (key1, key2, key1), off-curve, use=enc, alg=RS256, oversized coord.
	badCoord := make([]byte, 33)
	badCoord[0], badCoord[32] = 1, 2
	offX := big.NewInt(1).FillBytes(make([]byte, 32))
	offY := big.NewInt(1).FillBytes(make([]byte, 32))
	jwkSample := r246JWKMap("tmp", &priv1.PublicKey)
	jwkBody, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{
			r246JWKMap("kid-dup", &priv1.PublicKey),
			r246JWKMap("kid-dup", &priv1.PublicKey),
			r246JWKMap("kid-ambig", &priv1.PublicKey),
			r246JWKMap("kid-ambig", &priv2.PublicKey),
			r246JWKMap("kid-ambig", &priv1.PublicKey),
			{"kid": "kid-bad-curve", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(offX), "y": base64.RawURLEncoding.EncodeToString(offY)},
			{"kid": "kid-enc", "kty": "EC", "crv": "P-256", "use": "enc", "x": jwkSample["x"], "y": jwkSample["y"]},
			{"kid": "kid-rs256", "kty": "EC", "crv": "P-256", "alg": "RS256", "x": jwkSample["x"], "y": jwkSample["y"]},
			{"kid": "kid-big", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(badCoord), "y": jwkSample["y"]},
		},
	})

	var shouldFail, shouldPanic atomic.Bool
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          " , /projects/1/apps/a , /projects/2/apps/b , ",
		AdminEmails:       map[string]struct{}{"admin-a@example.test": {}, "kelvin@example.test": {}},
		JWKURL:            "https://iap.example.test/jwks",
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{
		Transport: r246RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if shouldPanic.Load() {
				panic("r246 simulated transport panic")
			}
			if shouldFail.Load() {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://evil.example.test/jwks"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(jwkBody)),
			}, nil
		}),
	}

	validClaims := func(overrides map[string]any) map[string]any {
		c := map[string]any{
			"iss": iapIssuer, "aud": "/projects/2/apps/b",
			"sub": "accounts.google.com:12345", "email": "  Admin-A@Example.Test  ",
			"iat": now.Unix() - 10, "nbf": now.Unix() - 10, "exp": now.Unix() + 60,
		}
		for k, val := range overrides {
			c[k] = val
		}
		return c
	}

	goodTok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": "kid-dup"}, validClaims(nil))
	if ident, err := v.VerifyToken(context.Background(), goodTok, now); err != nil || !ident.IsAdmin || ident.Email != "admin-a@example.test" {
		t.Fatalf("expected valid admin identity, got (%+v, %v)", ident, err)
	}
	for _, kid := range []string{"kid-ambig", "kid-bad-curve", "kid-enc", "kid-rs256", "kid-big"} {
		tok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": kid}, validClaims(nil))
		if _, err := v.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPUnknownKey) {
			t.Errorf("kid %q: got %v, want ErrIAPUnknownKey", kid, err)
		}
	}

	critTok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": "kid-dup", "crit": []string{"exp"}}, validClaims(nil))
	if _, err := v.VerifyToken(context.Background(), critTok, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected crit header rejected, got %v", err)
	}
	longKidTok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": strings.Repeat("k", maxIAPKidLen+1)}, validClaims(nil))
	if _, err := v.VerifyToken(context.Background(), longKidTok, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected overlong kid rejected, got %v", err)
	}
	maxKidTok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": strings.Repeat("k", maxIAPKidLen)}, validClaims(nil))
	if _, err := v.VerifyToken(context.Background(), maxKidTok, now); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("expected exact maxIAPKidLen kid to reach key lookup, got %v", err)
	}

	skewCases := []struct {
		name      string
		overrides map[string]any
		wantErr   error
	}{
		{"exp_at_minus_30", map[string]any{"exp": now.Unix() - 30, "iat": now.Unix() - 60, "nbf": now.Unix() - 60}, ErrIAPInvalidToken},
		{"exp_at_minus_29", map[string]any{"exp": now.Unix() - 29, "iat": now.Unix() - 60, "nbf": now.Unix() - 60}, nil},
		{"iat_at_plus_30", map[string]any{"iat": now.Unix() + 30, "nbf": now.Unix() - 10, "exp": now.Unix() + 60}, nil},
		{"iat_at_plus_31", map[string]any{"iat": now.Unix() + 31, "nbf": now.Unix() - 10, "exp": now.Unix() + 60}, ErrIAPInvalidToken},
		{"nbf_negative", map[string]any{"nbf": -1}, ErrIAPInvalidToken},
		{"nbf_equals_exp", map[string]any{"nbf": now.Unix() + 60, "exp": now.Unix() + 60}, ErrIAPInvalidToken},
		{"nbf_at_plus_30", map[string]any{"nbf": now.Unix() + 30, "exp": now.Unix() + 60}, nil},
		{"nbf_at_plus_31", map[string]any{"nbf": now.Unix() + 31, "exp": now.Unix() + 60}, ErrIAPInvalidToken},
		{"exp_equals_iat", map[string]any{"iat": now.Unix() - 10, "exp": now.Unix() - 10, "nbf": 0}, ErrIAPInvalidToken},
		{"email_kelvin_no_alias", map[string]any{"email": "\u212aelvin@example.test"}, ErrIAPUnauthorized},
		{"email_internal_tab", map[string]any{"email": "admin-a\t@example.test"}, ErrIAPInvalidToken},
		{"sub_cf_rune", map[string]any{"sub": "sub\u200b123"}, ErrIAPInvalidToken},
		{"aud_mismatch", map[string]any{"aud": "/projects/9/apps/z"}, ErrIAPInvalidAudience},
	}
	for _, tc := range skewCases {
		t.Run(tc.name, func(t *testing.T) {
			tok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": "kid-dup"}, validClaims(tc.overrides))
			_, err := v.VerifyToken(context.Background(), tok, now)
			if (tc.wantErr == nil && err != nil) || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("got err %v, want %v", err, tc.wantErr)
			}
		})
	}

	// VerifyRequest multi-header & proxy attestation.
	reqMulti := httptest.NewRequest(http.MethodGet, "/", nil)
	reqMulti.Header.Add(IAPAssertionHeader, goodTok)
	reqMulti.Header.Add(IAPAssertionHeader, goodTok)
	if _, err := v.VerifyRequest(context.Background(), reqMulti); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected duplicate IAP header rejected, got %v", err)
	}
	reqBlankValid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBlankValid.Header.Add(IAPAssertionHeader, "   ")
	reqBlankValid.Header.Add(IAPAssertionHeader, goodTok)
	if _, err := v.VerifyRequest(context.Background(), reqBlankValid); err != nil {
		t.Fatalf("expected blank + valid IAP header accepted, got %v", err)
	}
	reqMultiProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	reqMultiProxy.Header.Add(ProxyIAPAssertionHeader, goodTok)
	reqMultiProxy.Header.Add(ProxyAuthHeader, SignProxyAssertion(secret, goodTok, now))
	reqMultiProxy.Header.Add(ProxyAuthHeader, SignProxyAssertion(secret, goodTok, now))
	if _, err := v.VerifyRequest(context.Background(), reqMultiProxy); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("expected duplicate proxy auth header rejected, got %v", err)
	}

	// Stale cache fallback on transient refresh failure.
	now = now.Add(jwkCacheTTL + 2*time.Minute)
	shouldFail.Store(true)
	freshTok := r246SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": "kid-dup"}, validClaims(nil))
	if _, err := v.VerifyToken(context.Background(), freshTok, now); err != nil {
		t.Fatalf("expected cached key fallback on transient refresh failure, got %v", err)
	}

	// Singleflight panic recovery on uncached verifier must not wedge waiters.
	shouldFail.Store(false)
	shouldPanic.Store(true)
	vPanic := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/a",
		AdminEmails: map[string]struct{}{"admin-a@example.test": {}},
		JWKURL:      "https://iap.example.test/jwks",
	})
	vPanic.httpClient = v.httpClient
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := vPanic.getKey(context.Background(), "kid-dup")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err == nil || !strings.Contains(err.Error(), "panic") {
			t.Fatalf("expected recovered panic error, got %v", err)
		}
	}
	shouldPanic.Store(false)
	if _, err := vPanic.getKey(context.Background(), "kid-dup"); err != nil {
		t.Fatalf("expected verifier recovery after panic, got %v", err)
	}
}

func TestAuthHardenR246GoogleOAuthCallbackAndHelpers(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	hostCases := [][2]string{
		{"example.test:8443", "example.test:8443"},
		{"first.example.test, second.example.test", "first.example.test"},
		{"example.test:", ""},
		{"example.test:0", ""},
		{"example.test:65536", ""},
		{"example.test:080", ""},
		{"example.test:65535", "example.test:65535"},
		{"user@example.test", ""},
		{"example.test/path", ""},
		{"example.test;x=1", ""},
		{"example.test\u200b", ""},
		{strings.Repeat("a", 254), ""},
		{"[2001:db8::1]:8080", "[2001:db8::1]:8080"},
	}
	for _, tc := range hostCases {
		if got := sanitizeHostHeader(tc[0]); got != tc[1] {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}
	if sanitizeOAuthError("access_denied") != "access_denied" ||
		sanitizeOAuthError("bad/err?x=1") != "oauth_error" ||
		sanitizeOAuthError(strings.Repeat("a", 65)) != "oauth_error" {
		t.Fatalf("unexpected sanitizeOAuthError behavior")
	}
	if isValidOAuthEmail("a@b@example.test") || isValidOAuthEmail("@example.test") || isValidOAuthEmail("a@") || isValidOAuthEmail(" a@example.test") || isValidOAuthEmail(strings.Repeat("a", 245)+"@example.test") {
		t.Fatalf("expected invalid emails rejected")
	}
	if constantTimeEqualFold("", "") || constantTimeEqualFold("\u212aelvin@example.test", "kelvin@example.test") {
		t.Fatalf("unexpected constantTimeEqualFold match")
	}

	badAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID: "dummy-oauth-client-id", ClientSecret: "dummy-oauth-secret",
		AuthURL: "https://user@example.test/auth", CookieKey: []byte("r246-oauth-key-material"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth badAuth: %v", err)
	}
	rec := httptest.NewRecorder()
	badAuth.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for auth URL with userinfo, got %d", rec.Code)
	}

	var tokenRespBody, userRespBody atomic.Value
	var revokeCalls, revokeStatus atomic.Int32
	revokeStatus.Store(http.StatusOK)

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID: "dummy-oauth-client-id", ClientSecret: "dummy-oauth-secret",
		AuthURL:     "https://auth.example.test/authorize",
		TokenURL:    "https://token.example.test/token",
		UserInfoURL: "https://userinfo.example.test/me",
		RevokeURL:   "https://revoke.example.test/revoke",
		CookieKey:   []byte("r246-oauth-key-material"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }
	oauth.httpClient = &http.Client{
		Transport: r246RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case "https://token.example.test/token":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(tokenRespBody.Load().(string)))}, nil
			case "https://userinfo.example.test/me":
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(userRespBody.Load().(string)))}, nil
			case "https://revoke.example.test/revoke":
				revokeCalls.Add(1)
				return &http.Response{StatusCode: int(revokeStatus.Load()), Body: io.NopCloser(strings.NewReader(""))}, nil
			default:
				return nil, errors.New("unexpected URL: " + r.URL.String())
			}
		}),
	}

	startRec := httptest.NewRecorder()
	startReq := httptest.NewRequest(http.MethodGet, "http://internal.example.test/api/oauth/google/start?return_to=/host", nil)
	startReq.RemoteAddr = "127.0.0.1:9000"
	startReq.Header.Set("X-Forwarded-Proto", "https")
	startReq.Header.Set("X-Forwarded-Host", "public.example.test")
	oauth.HandleStart(nil)(startRec, startReq)
	loc, err := url.Parse(startRec.Header().Get("Location"))
	if err != nil || loc.Query().Get("redirect_uri") != "https://public.example.test/api/oauth/google/callback" {
		t.Fatalf("unexpected start redirect: %q err=%v", startRec.Header().Get("Location"), err)
	}
	stateCookie := startRec.Result().Cookies()[0]
	stateVal := loc.Query().Get("state")

	// Cross-AAD replay must fail.
	sessReplayReq := httptest.NewRequest(http.MethodGet, "/", nil)
	sessReplayReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: stateCookie.Value})
	if _, ok := oauth.ReadSession(sessReplayReq); ok {
		t.Fatalf("state cookie must not decrypt under session AAD")
	}

	// Duplicate state query param.
	cbDup := httptest.NewRecorder()
	cbDupReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+stateVal+"&state=other&code=abc", nil)
	cbDupReq.AddCookie(stateCookie)
	oauth.HandleCallback(nil)(cbDup, cbDupReq)
	if !strings.Contains(cbDup.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("expected state_mismatch, got %q", cbDup.Header().Get("Location"))
	}

	// Nonce mismatch triggers revoke.
	badNonce := "hdr." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`)) + ".sig"
	tokenRespBody.Store(`{"access_token":"dummy-tok-nonce","expires_in":10,"token_type":"Bearer","id_token":"` + badNonce + `"}`)
	userRespBody.Store(`{"email":"user-b@example.test","email_verified":true}`)
	cbNonce := httptest.NewRecorder()
	cbNonceReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+stateVal+"&code=abc", nil)
	cbNonceReq.AddCookie(stateCookie)
	oauth.HandleCallback(nil)(cbNonce, cbNonceReq)
	if !strings.Contains(cbNonce.Header().Get("Location"), "oauth_error=nonce_mismatch") || revokeCalls.Load() != 1 {
		t.Fatalf("expected nonce_mismatch + 1 revoke, got loc=%q revokes=%d", cbNonce.Header().Get("Location"), revokeCalls.Load())
	}

	// Unverified email triggers revoke.
	goodNonce := "hdr." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"`+loc.Query().Get("nonce")+`"}`)) + ".sig"
	tokenRespBody.Store(`{"access_token":"dummy-tok-unver","expires_in":10,"token_type":"Bearer","id_token":"` + goodNonce + `"}`)
	userRespBody.Store(`{"email":"user-b@example.test","email_verified":false}`)
	cbUnver := httptest.NewRecorder()
	cbUnverReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+stateVal+"&code=abc", nil)
	cbUnverReq.AddCookie(stateCookie)
	oauth.HandleCallback(nil)(cbUnver, cbUnverReq)
	if !strings.Contains(cbUnver.Header().Get("Location"), "oauth_error=userinfo_failed") || revokeCalls.Load() != 2 {
		t.Fatalf("expected userinfo_failed + 2 revokes, got loc=%q revokes=%d", cbUnver.Header().Get("Location"), revokeCalls.Load())
	}

	// Non-Bearer token type rejected.
	tokenRespBody.Store(`{"access_token":"dummy-tok-mac","expires_in":10,"token_type":"MAC"}`)
	cbMAC := httptest.NewRecorder()
	cbMACReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+stateVal+"&code=abc", nil)
	cbMACReq.AddCookie(stateCookie)
	oauth.HandleCallback(nil)(cbMAC, cbMACReq)
	if !strings.Contains(cbMAC.Header().Get("Location"), "oauth_error=token_exchange_failed") {
		t.Fatalf("expected token_exchange_failed, got %q", cbMAC.Header().Get("Location"))
	}

	// Successful callback clamps TTL (<=60 -> 3600).
	tokenRespBody.Store(`{"access_token":"dummy-tok-ok","expires_in":30,"token_type":"Bearer","id_token":"` + goodNonce + `"}`)
	userRespBody.Store(`{"email":"User-B@Example.Test","email_verified":true}`)
	cbOK := httptest.NewRecorder()
	cbOKReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+stateVal+"&code=abc", nil)
	cbOKReq.AddCookie(stateCookie)
	oauth.HandleCallback(nil)(cbOK, cbOKReq)
	var sessCookie *http.Cookie
	for _, c := range cbOK.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			sessCookie = c
		}
	}
	if cbOK.Header().Get("Location") != "/host?oauth=connected" || sessCookie == nil || sessCookie.MaxAge != 3600 {
		t.Fatalf("unexpected success callback: loc=%q cookie=%+v", cbOK.Header().Get("Location"), sessCookie)
	}

	readReq := httptest.NewRequest(http.MethodGet, "/", nil)
	readReq.AddCookie(sessCookie)
	now = now.Add(3600*time.Second - 31*time.Second)
	if sess, ok := oauth.ReadSession(readReq); !ok || sess.Email != "user-b@example.test" {
		t.Fatalf("expected session valid at exp-31s")
	}
	now = now.Add(time.Second)
	if _, ok := oauth.ReadSession(readReq); ok {
		t.Fatalf("expected session invalid at exp-30s")
	}

	// Disconnect with corrupt cookie does not call revoke; valid cookie revokes even on HTTP 500.
	before := revokeCalls.Load()
	discBad := httptest.NewRecorder()
	discBadReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discBadReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "invalid-ciphertext"})
	oauth.HandleDisconnect()(discBad, discBadReq)
	if revokeCalls.Load() != before {
		t.Fatalf("corrupt cookie must not trigger revoke")
	}
	revokeStatus.Store(http.StatusInternalServerError)
	discOK := httptest.NewRecorder()
	discOKReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discOKReq.AddCookie(sessCookie)
	oauth.HandleDisconnect()(discOK, discOKReq)
	if discOK.Code != http.StatusOK || revokeCalls.Load() != before+1 {
		t.Fatalf("expected disconnect 200 and revoke called, got status=%d revokes=%d", discOK.Code, revokeCalls.Load())
	}

	// Concurrent HandleStart + ReadSession under -race.
	var wg sync.WaitGroup
	now = time.Unix(1750000000, 0).UTC()
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 12 {
				r := httptest.NewRecorder()
				oauth.HandleStart(nil)(r, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
				_, _ = oauth.ReadSession(readReq)
			}
		}()
	}
	wg.Wait()
}
