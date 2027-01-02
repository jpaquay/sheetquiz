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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r251RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r251RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type r251ErrReadCloser struct {
	prefix []byte
	read   bool
	err    error
}

func (r *r251ErrReadCloser) Read(p []byte) (int, error) {
	if !r.read && len(r.prefix) > 0 {
		r.read = true
		n := copy(p, r.prefix)
		return n, nil
	}
	return 0, r.err
}

func (r *r251ErrReadCloser) Close() error { return nil }

func r251SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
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

func r251EncodeCoord(v *big.Int) string {
	buf := make([]byte, 32)
	v.FillBytes(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

func TestAuthHardenR251SessionStrictJSONAndSignerEdges(t *testing.T) {
	t.Run("decodeStrictJSONObject rejects malformed inputs", func(t *testing.T) {
		cases := []struct {
			name string
			in   []byte
		}{
			{"empty", []byte("")},
			{"whitespace only", []byte("   \n\t ")},
			{"invalid utf8", []byte{0xff, 0xfe}},
			{"array root", []byte(`["a","b"]`)},
			{"non-string key", []byte(`{1:"v"}`)},
			{"truncated value", []byte(`{"a":`)},
			{"unclosed object", []byte(`{"a":1`)},
			{"trailing object", []byte(`{"a":1}{}`)},
			{"trailing scalar", []byte(`{"a":1} true`)},
			{"duplicate key", []byte(`{"email":"u@example.test","email":"v@example.test"}`)},
			{"non-canonical key casing", []byte(`{"EMAIL":"u@example.test"}`)},
		}
		for _, tc := range cases {
			var dst map[string]any
			if err := decodeStrictJSONObject(tc.in, []string{"email"}, &dst); err == nil {
				t.Errorf("%s: expected error for %q, got nil", tc.name, string(tc.in))
			}
		}

		var okDst struct {
			Email string `json:"email"`
			Meta  []int  `json:"meta"`
		}
		if err := decodeStrictJSONObject([]byte(`{"email":"user@example.test","meta":[1,2]}`), []string{"email"}, &okDst); err != nil {
			t.Fatalf("valid strict JSON failed: %v", err)
		}
		if okDst.Email != "user@example.test" || len(okDst.Meta) != 2 {
			t.Fatalf("unexpected decoded payload: %+v", okDst)
		}
	})

	t.Run("nil signer safety and key isolation", func(t *testing.T) {
		var nilSigner *Signer
		if nilSigner.SignHost("ROOM1") != "" || nilSigner.SignHostWithTTL("ROOM1", time.Minute) != "" {
			t.Fatal("expected empty host tokens from nil signer")
		}
		if nilSigner.SignPlayer("ROOM1", "p1") != "" || nilSigner.SignPlayerWithTTL("ROOM1", "p1", time.Minute) != "" {
			t.Fatal("expected empty player tokens from nil signer")
		}
		if _, _, ok := nilSigner.Verify("h|ROOM1|9999999999|"+strings.Repeat("a", 64), "ROOM1"); ok {
			t.Fatal("nil signer must reject Verify")
		}
		if _, _, ok := nilSigner.VerifyAt("h|ROOM1|9999999999|"+strings.Repeat("a", 64), "ROOM1", time.Unix(100, 0)); ok {
			t.Fatal("nil signer must reject VerifyAt")
		}
		if nilSigner.KeyMaterial() != nil || nilSigner.macHex("x") != "" || nilSigner.verifyMAC("x", strings.Repeat("a", 64)) {
			t.Fatal("nil signer helper methods must fail closed")
		}

		s1, err := NewSigner("")
		if err != nil {
			t.Fatalf("NewSigner ephemeral 1: %v", err)
		}
		s2, err := NewSigner("")
		if err != nil {
			t.Fatalf("NewSigner ephemeral 2: %v", err)
		}
		km1 := s1.KeyMaterial()
		km2 := s2.KeyMaterial()
		if bytes.Equal(km1, km2) {
			t.Fatal("ephemeral signers must derive distinct key material")
		}
		snapshot := append([]byte(nil), km1...)
		for i := range km1 {
			km1[i] ^= 0xff
		}
		if !bytes.Equal(s1.KeyMaterial(), snapshot) {
			t.Fatal("mutating KeyMaterial output must not mutate signer state")
		}
	})

	t.Run("VerifyAt boundaries and malformed signatures", func(t *testing.T) {
		s, err := NewSigner("r251-unit-test-secret")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		base := time.Unix(1700000000, 0).UTC()
		s.now = func() time.Time { return base }

		tok := s.SignHostWithTTL("rm42", 10*time.Second)
		if tok == "" {
			t.Fatal("expected non-empty host token")
		}
		if role, _, ok := s.VerifyAt(tok, "rm42", base.Add(9*time.Second)); !ok || role != RoleHost {
			t.Fatalf("expected valid host token at exp-1, got role=%q ok=%v", role, ok)
		}
		if _, _, ok := s.VerifyAt(tok, "rm42", base.Add(10*time.Second)); ok {
			t.Fatal("expected host token to expire at exact exp")
		}
		// Uppercase hex signature must be rejected.
		parts := strings.Split(tok, "|")
		upperSigTok := parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + strings.ToUpper(parts[3])
		if _, _, ok := s.VerifyAt(upperSigTok, "RM42", base); ok {
			t.Fatal("uppercase hex signature must be rejected")
		}
		// Leading-zero exp claim must be rejected even if validly MAC'd.
		leadPayload := "h|RM42|0" + parts[2]
		leadTok := leadPayload + "|" + s.macHex(leadPayload)
		if _, _, ok := s.VerifyAt(leadTok, "RM42", base); ok {
			t.Fatal("leading-zero exp claim must be rejected")
		}
		// Oversized expectedRoom must be rejected.
		if _, _, ok := s.VerifyAt(tok, strings.Repeat("R", maxSessionTokenLen+1), base); ok {
			t.Fatal("oversized expectedRoom must be rejected")
		}
		// Player ID with format rune must be rejected.
		if pTok := s.SignPlayerWithTTL("RM42", "p\u200b1", time.Minute); pTok != "" {
			t.Fatal("player ID with Cf rune must not sign")
		}
	})

	t.Run("IsTrustedProxyAddr and IsHTTPS edge cases", func(t *testing.T) {
		addrCases := []struct {
			addr string
			want bool
		}{
			{"127.0.0.1:8080", true},
			{"[::ffff:127.0.0.1]:8080", true},
			{"100.64.0.1:443", true},
			{"100.127.255.254:443", true},
			{"100.128.0.1:443", false},
			{"203.0.113.10:8080", false},
			{"198.51.100.5", false},
			{"[2001:db8::1]:443", false},
			{"not-an-ip:8080", false},
		}
		for _, tc := range addrCases {
			if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
				t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		}

		req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
		req.RemoteAddr = "10.0.0.5:8080"
		req.Header.Set("X-Forwarded-Proto", "https, http")
		if !IsHTTPS(req) {
			t.Fatal("expected first X-Forwarded-Proto hop https to win for trusted proxy")
		}
		req.RemoteAddr = "203.0.113.5:8080"
		if IsHTTPS(req) {
			t.Fatal("untrusted proxy must not trust X-Forwarded-Proto")
		}
		if IsHTTPS(nil) {
			t.Fatal("nil request must return false")
		}
	})
}

func TestAuthHardenR251IAPJWKAmbiguousNilRespAndRefreshRace(t *testing.T) {
	priv1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key 1: %v", err)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key 2: %v", err)
	}
	priv384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("gen p384 key: %v", err)
	}

	t.Run("fetchAndStoreKeys nil response and ambiguous kids", func(t *testing.T) {
		vNilResp := NewIAPVerifier(IAPConfig{
			Audience: "/projects/1/apps/test",
			JWKURL:   "https://iap.example.test/jwks",
		})
		vNilResp.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, nil
			}),
		}
		if err := vNilResp.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "nil *Response") {
			t.Fatalf("expected nil response error, got %v", err)
		}

		// Build a JWK set with:
		// - k-same appearing twice identically (kept)
		// - k-amb appearing twice with different keys plus a 3rd entry (dropped completely)
		// - invalid curve / use / alg / kid / oversized X / off-curve entries (skipped)
		jwksPayload := map[string]any{
			"keys": []map[string]any{
				{
					"kid": "k-same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-amb", "kty": "EC", "crv": "P-256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-amb", "kty": "EC", "crv": "P-256",
					"x": r251EncodeCoord(priv2.PublicKey.X),
					"y": r251EncodeCoord(priv2.PublicKey.Y),
				},
				{
					"kid": "k-amb", "kty": "EC", "crv": "P-256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-p384", "kty": "EC", "crv": "P-384",
					"x": base64.RawURLEncoding.EncodeToString(priv384.PublicKey.X.Bytes()),
					"y": base64.RawURLEncoding.EncodeToString(priv384.PublicKey.Y.Bytes()),
				},
				{
					"kid": "k-enc", "kty": "EC", "crv": "P-256", "use": "enc",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-rs256", "kty": "EC", "crv": "P-256", "alg": "RS256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-cf\u200b", "kty": "EC", "crv": "P-256",
					"x": r251EncodeCoord(priv1.PublicKey.X),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-wide", "kty": "EC", "crv": "P-256",
					"x": base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 33)),
					"y": r251EncodeCoord(priv1.PublicKey.Y),
				},
				{
					"kid": "k-off", "kty": "EC", "crv": "P-256",
					"x": r251EncodeCoord(big.NewInt(1)),
					"y": r251EncodeCoord(big.NewInt(1)),
				},
			},
		}
		rawJWKS, _ := json.Marshal(jwksPayload)
		v := NewIAPVerifier(IAPConfig{
			Audience: "/projects/1/apps/test",
			JWKURL:   "https://iap.example.test/jwks",
		})
		v.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(rawJWKS)),
					Header:     make(http.Header),
				}, nil
			}),
		}
		if err := v.fetchAndStoreKeys(context.Background()); err != nil {
			t.Fatalf("fetchAndStoreKeys: %v", err)
		}
		v.mu.RLock()
		_, hasSame := v.keys["k-same"]
		_, hasAmb := v.keys["k-amb"]
		count := len(v.keys)
		v.mu.RUnlock()
		if !hasSame || hasAmb || count != 1 {
			t.Fatalf("unexpected keys after ambiguity filter: hasSame=%v hasAmb=%v count=%d", hasSame, hasAmb, count)
		}
	})

	t.Run("VerifyProxyAssertion skew and format boundaries", func(t *testing.T) {
		secret := []byte("r251-proxy-secret")
		now := time.Unix(1700001000, 0).UTC()
		jwt := "hdr.pay.sig"

		validPast := SignProxyAssertion(secret, jwt, now.Add(-proxyAuthMaxSkewSec*time.Second))
		if !VerifyProxyAssertion(secret, jwt, validPast, now) {
			t.Fatal("exact negative skew boundary should be accepted")
		}
		invalidPast := SignProxyAssertion(secret, jwt, now.Add(-(proxyAuthMaxSkewSec+1)*time.Second))
		if VerifyProxyAssertion(secret, jwt, invalidPast, now) {
			t.Fatal("beyond negative skew boundary must be rejected")
		}
		validFuture := SignProxyAssertion(secret, jwt, now.Add(proxyAuthMaxSkewSec*time.Second))
		if !VerifyProxyAssertion(secret, jwt, validFuture, now) {
			t.Fatal("exact positive skew boundary should be accepted")
		}
		invalidFuture := SignProxyAssertion(secret, jwt, now.Add((proxyAuthMaxSkewSec+1)*time.Second))
		if VerifyProxyAssertion(secret, jwt, invalidFuture, now) {
			t.Fatal("beyond positive skew boundary must be rejected")
		}
		if VerifyProxyAssertion(secret, jwt, validPast, time.Unix(0, 0)) {
			t.Fatal("epoch zero now must be rejected")
		}
		parts := strings.Split(validPast, ".")
		if VerifyProxyAssertion(secret, jwt, "0"+parts[0]+"."+parts[1], now) {
			t.Fatal("leading zero timestamp must be rejected")
		}
		if VerifyProxyAssertion(secret, jwt, parts[0]+"."+strings.ToUpper(parts[1]), now) {
			t.Fatal("uppercase hex proxy MAC must be rejected")
		}
		cfJWT := "hdr.\u200bpay.sig"
		cfSig := SignProxyAssertion(secret, cfJWT, now)
		if VerifyProxyAssertion(secret, cfJWT, cfSig, now) {
			t.Fatal("Cf rune in IAP JWT must be rejected")
		}
	})

	t.Run("refreshKeys singleflight cancel isolation and nil safety", func(t *testing.T) {
		var nilV *IAPVerifier
		if err := nilV.refreshKeys(context.Background()); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("nil refreshKeys expected ErrIAPInvalidToken, got %v", err)
		}
		if err := nilV.fetchAndStoreKeys(context.Background()); err == nil {
			t.Fatal("nil fetchAndStoreKeys expected error")
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var fetches atomic.Int32
		rawJWKS, _ := json.Marshal(map[string]any{
			"keys": []map[string]any{{
				"kid": "k1", "kty": "EC", "crv": "P-256",
				"x": r251EncodeCoord(priv1.PublicKey.X),
				"y": r251EncodeCoord(priv1.PublicKey.Y),
			}},
		})
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/test",
			AdminEmails: ParseAdminEmails("user@example.test"),
			JWKURL:      "https://iap.example.test/jwks",
		})
		v.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				if fetches.Add(1) == 1 {
					close(entered)
					<-release
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(rawJWKS)),
					Header:     make(http.Header),
				}, nil
			}),
		}

		var wg sync.WaitGroup
		wg.Add(3)
		var errLeader, errWaiter, errCanceled error
		go func() {
			defer wg.Done()
			errLeader = v.refreshKeys(nil) //nolint:staticcheck // intentionally testing nil ctx handling
		}()
		<-entered
		cancelCtx, cancel := context.WithCancel(context.Background())
		go func() {
			defer wg.Done()
			errCanceled = v.refreshKeys(cancelCtx)
		}()
		go func() {
			defer wg.Done()
			errWaiter = v.refreshKeys(context.Background())
		}()
		time.Sleep(15 * time.Millisecond)
		cancel()
		time.Sleep(15 * time.Millisecond)
		close(release)
		wg.Wait()

		if errLeader != nil || errWaiter != nil {
			t.Fatalf("leader/waiter failed: leader=%v waiter=%v", errLeader, errWaiter)
		}
		if !errors.Is(errCanceled, context.Canceled) {
			t.Fatalf("expected context.Canceled for canceled follower, got %v", errCanceled)
		}
		if fetches.Load() != 1 {
			t.Fatalf("expected singleflight to perform 1 fetch, got %d", fetches.Load())
		}

		// Verify token signed with k1 concurrently.
		now := time.Now().UTC()
		jwt := r251SignJWT(t, priv1, map[string]any{"alg": "ES256", "kid": "k1"}, map[string]any{
			"iss":   "https://cloud.google.com/iap",
			"aud":   "/projects/1/apps/test",
			"email": "user@example.test",
			"sub":   "sub-1",
			"iat":   now.Add(-time.Minute).Unix(),
			"exp":   now.Add(time.Hour).Unix(),
		})
		var verifyWG sync.WaitGroup
		for i := 0; i < 8; i++ {
			verifyWG.Add(1)
			go func() {
				defer verifyWG.Done()
				ident, err := v.VerifyToken(context.Background(), jwt, now)
				if err != nil || ident == nil || ident.Email != "user@example.test" {
					t.Errorf("concurrent VerifyToken failed: ident=%+v err=%v", ident, err)
				}
			}()
		}
		verifyWG.Wait()
	})
}

func TestAuthHardenR251GoogleOAuthNilClientReadErrAndFlows(t *testing.T) {
	t.Run("nil receiver and missing httpClient fail closed", func(t *testing.T) {
		var nilOAuth *GoogleOAuth
		emptyOAuth := &GoogleOAuth{}
		for name, g := range map[string]*GoogleOAuth{"nil": nilOAuth, "empty": emptyOAuth} {
			if err := g.revokeToken(context.Background(), "tok"); err == nil {
				t.Errorf("%s: revokeToken expected error", name)
			}
			if _, err := g.exchangeCode(context.Background(), "c", "https://example.test/cb", "v"); err == nil {
				t.Errorf("%s: exchangeCode expected error", name)
			}
			if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil {
				t.Errorf("%s: fetchUserEmail expected error", name)
			}
		}
	})

	t.Run("fetchUserEmail and exchangeCode error matrix", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r251",
			ClientSecret: "client-secret-r251",
			TokenURL:     "https://oauth.example.test/token",
			UserInfoURL:  "https://oauth.example.test/userinfo",
			RevokeURL:    "https://oauth.example.test/revoke",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		// Mid-stream read error.
		g.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body: &r251ErrReadCloser{
						prefix: []byte(`{"email":"u@example.test"`),
						err:    errors.New("stream reset"),
					},
					Header: make(http.Header),
				}, nil
			}),
		}
		if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil || !strings.Contains(err.Error(), "stream reset") {
			t.Fatalf("expected stream reset error, got %v", err)
		}

		// Duplicate / non-canonical / unverified / invalid email responses.
		badUserBodies := []string{
			`{"email":"u@example.test","email":"v@example.test","email_verified":true}`,
			`{"EMAIL":"u@example.test","email_verified":true}`,
			`{"email":"u@example.test","email_verified":false}`,
			`{"email":"not-an-email","email_verified":true}`,
		}
		for _, body := range badUserBodies {
			b := body
			g.httpClient = &http.Client{
				Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(b)),
						Header:     make(http.Header),
					}, nil
				}),
			}
			if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil {
				t.Errorf("fetchUserEmail(%s) expected error", b)
			}
		}

		// exchangeCode rejects Basic token_type, unsafe Cf rune, and oversized id_token.
		badTokenBodies := []string{
			`{"access_token":"tok","token_type":"Basic","expires_in":3600}`,
			`{"access_token":"tok\u200bx","token_type":"Bearer","expires_in":3600}`,
			`{"access_token":"tok","token_type":"Bearer","expires_in":3600,"id_token":"` + strings.Repeat("a", maxOAuthIDTokenLen+1) + `"}`,
		}
		for _, body := range badTokenBodies {
			b := body
			g.httpClient = &http.Client{
				Transport: r251RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(b)),
						Header:     make(http.Header),
					}, nil
				}),
			}
			if _, err := g.exchangeCode(context.Background(), "c", "https://example.test/cb", "v"); err == nil {
				t.Errorf("exchangeCode(%s) expected error", b[:48])
			}
		}
	})

	t.Run("HandleDisconnect skips unsafe token and HandleCallback clamps TTL and revokes unauthorized", func(t *testing.T) {
		var revokeCalls atomic.Int32
		now := time.Unix(1700002000, 0).UTC()
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("gen key: %v", err)
		}
		iap := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/test",
			AdminEmails: ParseAdminEmails("allowed@example.test"),
			JWKURL:      "https://iap.example.test/jwks",
		})
		iap.now = func() time.Time { return now }
		iap.keys = map[string]*ecdsa.PublicKey{"k1": &priv.PublicKey}
		iap.fetchedAt = now

		var nextUserEmail atomic.Value
		nextUserEmail.Store("other@example.test")
		var nextExpiresIn atomic.Int32
		nextExpiresIn.Store(30) // <= 60 => clamped to 3600

		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r251",
			ClientSecret: "client-secret-r251",
			CookieKey:    []byte("r251-oauth-cookie-key"),
			AuthURL:      "https://oauth.example.test/auth",
			TokenURL:     "https://oauth.example.test/token",
			UserInfoURL:  "https://oauth.example.test/userinfo",
			RevokeURL:    "https://oauth.example.test/revoke",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		g.now = func() time.Time { return now }
		g.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/revoke" {
					revokeCalls.Add(1)
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Body:       io.NopCloser(strings.NewReader("fail")),
						Header:     make(http.Header),
					}, nil
				}
				em := nextUserEmail.Load().(string)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"email":"` + em + `","email_verified":true}`)),
					Header:     make(http.Header),
				}, nil
			}),
		}

		// Disconnect with unsafe token must not call revoke endpoint, but must clear cookie.
		sealedUnsafe, err := g.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "user@example.test",
			AccessToken: "bad token\nwith newline",
			ExpiresAt:   now.Add(time.Hour).Unix(),
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("seal unsafe session: %v", err)
		}
		discReq := httptest.NewRequest(http.MethodPost, "https://example.test/auth/disconnect", nil)
		discReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedUnsafe})
		discRec := httptest.NewRecorder()
		g.HandleDisconnect()(discRec, discReq)
		if discRec.Code != http.StatusOK && discRec.Code != http.StatusNoContent {
			t.Fatalf("unexpected disconnect status: %d", discRec.Code)
		}
		if revokeCalls.Load() != 0 {
			t.Fatalf("unsafe access token must skip revoke, got %d calls", revokeCalls.Load())
		}

		// AAD cross-use: presenting session-sealed cookie as state cookie must be rejected.
		cbAADReq := httptest.NewRequest(http.MethodGet, "https://example.test/auth/callback?code=c1&state=s1", nil)
		cbAADReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedUnsafe})
		cbAADRec := httptest.NewRecorder()
		g.HandleCallback(iap)(cbAADRec, cbAADReq)
		if loc := cbAADRec.Header().Get("Location"); !strings.Contains(loc, "oauth_error=invalid_state") {
			t.Fatalf("AAD cross-use expected invalid_state redirect, got %d loc=%q", cbAADRec.Code, loc)
		}

		// Valid callback flow with unauthorized email triggers revoke + redirect, and TTL clamping.
		var activeNonce atomic.Value
		activeNonce.Store("")
		g.httpClient = &http.Client{
			Transport: r251RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/revoke":
					revokeCalls.Add(1)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader("")),
						Header:     make(http.Header),
					}, nil
				case "/token":
					n := activeNonce.Load().(string)
					payload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"` + n + `"}`))
					body, _ := json.Marshal(map[string]any{
						"access_token": "tok-r251-valid",
						"token_type":   "Bearer",
						"expires_in":   int(nextExpiresIn.Load()),
						"id_token":     "hdr." + payload + ".sig",
					})
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(body)),
						Header:     make(http.Header),
					}, nil
				default:
					em := nextUserEmail.Load().(string)
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(`{"email":"` + em + `","email_verified":true}`)),
						Header:     make(http.Header),
					}, nil
				}
			}),
		}

		iapJWT := r251SignJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k1"}, map[string]any{
			"iss":   "https://cloud.google.com/iap",
			"aud":   "/projects/1/apps/test",
			"email": "allowed@example.test",
			"sub":   "sub-allowed",
			"iat":   now.Add(-time.Minute).Unix(),
			"exp":   now.Add(time.Hour).Unix(),
		})

		startReq := httptest.NewRequest(http.MethodGet, "https://example.test/auth/start?return_to=/host", nil)
		startReq.Header.Set(IAPAssertionHeader, iapJWT)
		startRec := httptest.NewRecorder()
		g.HandleStart(iap)(startRec, startReq)
		if startRec.Code != http.StatusFound {
			t.Fatalf("HandleStart expected 302, got %d body=%s", startRec.Code, startRec.Body.String())
		}
		authLoc, err := url.Parse(startRec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse auth redirect: %v", err)
		}
		stateVal := authLoc.Query().Get("state")
		activeNonce.Store(authLoc.Query().Get("nonce"))
		var stateCookie *http.Cookie
		for _, c := range startRec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil {
			t.Fatal("missing oauth state cookie")
		}

		// Case 1: unauthorized Google email => revoked + redirect unauthorized_email.
		nextUserEmail.Store("other@example.test")
		cbReq1 := httptest.NewRequest(http.MethodGet, "https://example.test/auth/callback?code=c1&state="+url.QueryEscape(stateVal), nil)
		cbReq1.Header.Set(IAPAssertionHeader, iapJWT)
		cbReq1.AddCookie(stateCookie)
		cbRec1 := httptest.NewRecorder()
		g.HandleCallback(iap)(cbRec1, cbReq1)
		if loc := cbRec1.Header().Get("Location"); !strings.Contains(loc, "oauth_error=unauthorized_email") {
			t.Fatalf("expected unauthorized_email redirect, got %q", loc)
		}
		if revokeCalls.Load() != 1 {
			t.Fatalf("expected 1 revoke on unauthorized email, got %d", revokeCalls.Load())
		}

		// Case 2: expires_in=30 clamped to 3600.
		nextUserEmail.Store("allowed@example.test")
		nextExpiresIn.Store(30)
		cbReq2 := httptest.NewRequest(http.MethodGet, "https://example.test/auth/callback?code=c2&state="+url.QueryEscape(stateVal), nil)
		cbReq2.Header.Set(IAPAssertionHeader, iapJWT)
		cbReq2.AddCookie(stateCookie)
		cbRec2 := httptest.NewRecorder()
		g.HandleCallback(iap)(cbRec2, cbReq2)
		if loc := cbRec2.Header().Get("Location"); !strings.Contains(loc, "oauth=connected") {
			t.Fatalf("expected connected redirect, got %q", loc)
		}
		var sessCookie *http.Cookie
		for _, c := range cbRec2.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				sessCookie = c
			}
		}
		if sessCookie == nil || sessCookie.MaxAge != 3600 {
			t.Fatalf("expected MaxAge clamped to 3600, got %+v", sessCookie)
		}

		// Case 3: expires_in > maxOAuthSessionTTL clamped to maxOAuthSessionTTL.
		nextExpiresIn.Store(maxOAuthSessionTTL + 5000)
		cbReq3 := httptest.NewRequest(http.MethodGet, "https://example.test/auth/callback?code=c3&state="+url.QueryEscape(stateVal), nil)
		cbReq3.Header.Set(IAPAssertionHeader, iapJWT)
		cbReq3.AddCookie(stateCookie)
		cbRec3 := httptest.NewRecorder()
		g.HandleCallback(iap)(cbRec3, cbReq3)
		sessCookie = nil
		for _, c := range cbRec3.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				sessCookie = c
			}
		}
		if sessCookie == nil || sessCookie.MaxAge != maxOAuthSessionTTL {
			t.Fatalf("expected MaxAge clamped to %d, got %+v", maxOAuthSessionTTL, sessCookie)
		}

		// Concurrent ReadSession under -race.
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := httptest.NewRequest(http.MethodGet, "https://example.test/", nil)
				r.AddCookie(sessCookie)
				sess, ok := g.ReadSession(r)
				if !ok || sess.Email != "allowed@example.test" {
					t.Errorf("concurrent ReadSession failed: ok=%v sess=%+v", ok, sess)
				}
			}()
		}
		wg.Wait()
	})
}
