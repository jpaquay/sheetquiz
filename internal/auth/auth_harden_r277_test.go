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
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r277RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r277RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type r277ErrReader struct {
	prefix []byte
	sent   bool
	err    error
}

func (r *r277ErrReader) Read(p []byte) (int, error) {
	if !r.sent && len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		if len(r.prefix) == 0 {
			r.sent = true
		}
		return n, nil
	}
	return 0, r.err
}

func r277SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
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
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r277JWKBody(t *testing.T, kid string, pub *ecdsa.PublicKey) string {
	t.Helper()
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	b, err := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(x),
				"y":   base64.RawURLEncoding.EncodeToString(y),
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal JWK: %v", err)
	}
	return string(b)
}

func TestAuthHardenR277IAPEmptyResponseReadErrAndProxySkewBoundaries(t *testing.T) {
	t.Run("fetchAndStoreKeys rejects nil response and read error", func(t *testing.T) {
		vNil := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/demo",
			AdminEmails: map[string]struct{}{"admin@example.invalid": {}},
			JWKURL:      "https://keys.example.invalid/jwk",
		})
		vNil.httpClient = &http.Client{
			Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return nil, nil
			}),
		}
		if err := vNil.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "nil *Response") {
			t.Fatalf("nil response: got err=%v, want nil *Response error", err)
		}

		vReadErr := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/demo",
			AdminEmails: map[string]struct{}{"admin@example.invalid": {}},
			JWKURL:      "https://keys.example.invalid/jwk",
		})
		vReadErr.httpClient = &http.Client{
			Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(&r277ErrReader{prefix: []byte(`{"keys":[`), err: errors.New("stream reset")}),
				}, nil
			}),
		}
		if err := vReadErr.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "read IAP JWKs") {
			t.Fatalf("read error: got err=%v, want read IAP JWKs error", err)
		}
	})

	t.Run("VerifyProxyAssertion exact skew boundaries and formatting guards", func(t *testing.T) {
		secret := []byte("0123456789abcdef0123456789abcdef")
		now := time.Unix(1_700_000_000, 0).UTC()
		jwtTok := "hdr.pay.sig"

		if !VerifyProxyAssertion(secret, jwtTok, SignProxyAssertion(secret, jwtTok, now.Add(proxyAuthMaxSkewSec*time.Second)), now) {
			t.Fatal("exact +maxSkew should be accepted")
		}
		if VerifyProxyAssertion(secret, jwtTok, SignProxyAssertion(secret, jwtTok, now.Add((proxyAuthMaxSkewSec+1)*time.Second)), now) {
			t.Fatal("+maxSkew+1 should be rejected")
		}
		if !VerifyProxyAssertion(secret, jwtTok, SignProxyAssertion(secret, jwtTok, now.Add(-proxyAuthMaxSkewSec*time.Second)), now) {
			t.Fatal("exact -maxSkew should be accepted")
		}
		if VerifyProxyAssertion(secret, jwtTok, SignProxyAssertion(secret, jwtTok, now.Add(-(proxyAuthMaxSkewSec+1)*time.Second)), now) {
			t.Fatal("-maxSkew-1 should be rejected")
		}
		validSig := SignProxyAssertion(secret, jwtTok, now)
		if VerifyProxyAssertion(secret, jwtTok, strings.ToUpper(validSig), now) {
			t.Fatal("uppercase hex signature must be rejected")
		}
		if VerifyProxyAssertion(secret, jwtTok, "0"+validSig, now) {
			t.Fatal("leading zero timestamp must be rejected")
		}
		if VerifyProxyAssertion(secret, jwtTok, validSig, time.Unix(0, 0).UTC()) {
			t.Fatal("epoch zero now must be rejected")
		}
	})

	t.Run("VerifyRequest partial and duplicate proxy headers", func(t *testing.T) {
		secret := []byte("0123456789abcdef0123456789abcdef")
		v := NewIAPVerifier(IAPConfig{
			Required:          true,
			Audience:          "/projects/1/apps/demo",
			AdminEmails:       map[string]struct{}{"admin@example.invalid": {}},
			ProxySharedSecret: secret,
		})

		reqOnlyJWT := httptest.NewRequest(http.MethodGet, "/host", nil)
		reqOnlyJWT.Header.Set(ProxyIAPAssertionHeader, "hdr.pay.sig")
		if _, err := v.VerifyRequest(context.Background(), reqOnlyJWT); !errors.Is(err, ErrIAPMissingHeader) {
			t.Fatalf("only proxied JWT: got %v, want ErrIAPMissingHeader", err)
		}

		reqOnlyAuth := httptest.NewRequest(http.MethodGet, "/host", nil)
		reqOnlyAuth.Header.Set(ProxyAuthHeader, "1700000000."+strings.Repeat("a", 64))
		if _, err := v.VerifyRequest(context.Background(), reqOnlyAuth); !errors.Is(err, ErrIAPMissingHeader) {
			t.Fatalf("only proxy auth: got %v, want ErrIAPMissingHeader", err)
		}

		reqDup := httptest.NewRequest(http.MethodGet, "/host", nil)
		reqDup.Header.Add(ProxyIAPAssertionHeader, "one")
		reqDup.Header.Add(ProxyIAPAssertionHeader, "two")
		reqDup.Header.Set(ProxyAuthHeader, "1700000000."+strings.Repeat("a", 64))
		if _, err := v.VerifyRequest(context.Background(), reqDup); !errors.Is(err, ErrIAPInvalidProxyAuth) {
			t.Fatalf("duplicate proxied JWT: got %v, want ErrIAPInvalidProxyAuth", err)
		}
	})
}

func TestAuthHardenR277IAPVerifyTokenHeaderAndClaimBoundaries(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/demo",
		AdminEmails: map[string]struct{}{"admin@example.invalid": {}},
		JWKURL:      "https://keys.example.invalid/jwk",
	})
	v.now = func() time.Time { return now }
	jwkBody := r277JWKBody(t, "k-r277", &priv.PublicKey)
	v.httpClient = &http.Client{
		Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(jwkBody)),
			}, nil
		}),
	}

	baseHeader := map[string]any{"alg": "ES256", "kid": "k-r277"}
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/1/apps/demo",
			"sub":   "sub-1",
			"email": "admin@example.invalid",
			"iat":   now.Unix() - 10,
			"nbf":   now.Unix() - 10,
			"exp":   now.Unix() + 300,
		}
	}

	if _, err := v.VerifyToken(context.Background(), r277SignJWT(t, priv, baseHeader, baseClaims()), now); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}

	cases := []struct {
		name   string
		header map[string]any
		mutate func(map[string]any)
	}{
		{
			name:   "RS256 rejected",
			header: map[string]any{"alg": "RS256", "kid": "k-r277"},
		},
		{
			name:   "non-empty crit rejected",
			header: map[string]any{"alg": "ES256", "kid": "k-r277", "crit": []string{"exp"}},
		},
		{
			name:   "kid with space rejected",
			header: map[string]any{"alg": "ES256", "kid": "k r277"},
		},
		{
			name:   "nbf equals exp rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["nbf"] = c["exp"] },
		},
		{
			name:   "nbf beyond +30s skew rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["nbf"] = now.Unix() + 31 },
		},
		{
			name:   "iat beyond +30s skew rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["iat"] = now.Unix() + 31 },
		},
		{
			name:   "exp beyond -30s skew rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["exp"] = now.Unix() - 31 },
		},
		{
			name:   "email with NBSP rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["email"] = "admin@example.invalid\u00a0" },
		},
		{
			name:   "sub with format rune rejected",
			header: baseHeader,
			mutate: func(c map[string]any) { c["sub"] = "sub\u200b1" },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := baseClaims()
			if tc.mutate != nil {
				tc.mutate(c)
			}
			tok := r277SignJWT(t, priv, tc.header, c)
			if _, err := v.VerifyToken(context.Background(), tok, now); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}
}

func TestAuthHardenR277GoogleOAuthExchangeReadErrSessionTTLAndAAD(t *testing.T) {
	now := time.Unix(1_700_000_000, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r277",
		ClientSecret: "client-secret-r277",
		CookieKey:    []byte("r277-oauth-cookie-key-32-bytes!!"),
		AuthURL:      "https://auth.example.invalid/authorize",
		TokenURL:     "https://token.example.invalid/token",
		UserInfoURL:  "https://user.example.invalid/info",
		RevokeURL:    "https://revoke.example.invalid/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }

	t.Run("exchangeCode read error and strict JSON validation", func(t *testing.T) {
		g.httpClient = &http.Client{
			Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(&r277ErrReader{prefix: []byte(`{"access_token":"`), err: errors.New("broken pipe")}),
				}, nil
			}),
		}
		if _, err := g.exchangeCode(context.Background(), "code1", "https://app.example.invalid/cb", "verifier1"); err == nil {
			t.Fatal("expected error when token response body fails mid-read")
		}

		badBodies := []struct {
			name string
			body string
		}{
			{"non-bearer token type", `{"access_token":"tok1","token_type":"MAC"}`},
			{"oversized access token", fmt.Sprintf(`{"access_token":"%s"}`, strings.Repeat("a", maxOAuthAccessTokenLen+1))},
			{"control char in access token", `{"access_token":"tok\u0007bad"}`},
			{"oversized id_token", fmt.Sprintf(`{"access_token":"tok1","id_token":"%s"}`, strings.Repeat("b", maxOAuthIDTokenLen+1))},
			{"duplicate json key", `{"access_token":"tok1","access_token":"tok2"}`},
			{"non-canonical key casing", `{"Access_Token":"tok1"}`},
			{"oversized body", fmt.Sprintf(`{"access_token":"tok1","pad":"%s"}`, strings.Repeat("z", (1<<20)+10))},
		}
		for _, tc := range badBodies {
			t.Run(tc.name, func(t *testing.T) {
				g.httpClient = &http.Client{
					Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(tc.body)),
						}, nil
					}),
				}
				if _, err := g.exchangeCode(context.Background(), "code1", "https://app.example.invalid/cb", "verifier1"); err == nil {
					t.Fatalf("%s: expected error, got nil", tc.name)
				}
			})
		}

		// Nil httpClient guard.
		gNilClient := &GoogleOAuth{}
		if _, err := gNilClient.exchangeCode(context.Background(), "c", "r", "v"); err == nil {
			t.Fatal("nil httpClient must return error")
		}
	})

	t.Run("ReadSession TTL boundary overflow guard and AAD separation", func(t *testing.T) {
		seal := func(s GoogleOAuthSession, aad string) string {
			tok, err := g.sealJSONWithAAD(s, aad)
			if err != nil {
				t.Fatalf("sealJSONWithAAD: %v", err)
			}
			return tok
		}
		makeReq := func(val string) *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
			return r
		}

		// Exact boundary: ExpiresAt == unixNow+30 rejected, +31 accepted.
		exp30 := seal(GoogleOAuthSession{Email: "user@example.invalid", AccessToken: "tok-ok", ExpiresAt: now.Unix() + 30}, oauthAADSession)
		if _, ok := g.ReadSession(makeReq(exp30)); ok {
			t.Fatal("ExpiresAt == now+30 must be rejected")
		}
		exp31 := seal(GoogleOAuthSession{Email: "user@example.invalid", AccessToken: "tok-ok", ExpiresAt: now.Unix() + 31}, oauthAADSession)
		if sess, ok := g.ReadSession(makeReq(exp31)); !ok || sess.Email != "user@example.invalid" {
			t.Fatalf("ExpiresAt == now+31 should be accepted, got (%+v, %v)", sess, ok)
		}

		// Cross-AAD mismatch rejected.
		wrongAAD := seal(GoogleOAuthSession{Email: "user@example.invalid", AccessToken: "tok-ok", ExpiresAt: now.Unix() + 300}, oauthAADState)
		if _, ok := g.ReadSession(makeReq(wrongAAD)); ok {
			t.Fatal("state-AAD ciphertext must not decrypt as session cookie")
		}

		// Overflow guard: unixNow > math.MaxInt64 - 30.
		savedNow := g.now
		g.now = func() time.Time { return time.Unix(math.MaxInt64-20, 0).UTC() }
		if _, ok := g.ReadSession(makeReq(exp31)); ok {
			t.Fatal("near-MaxInt64 now must be rejected safely")
		}
		g.now = savedNow

		// Nil receiver / whitespace / oversized ciphertext.
		var nilOAuth *GoogleOAuth
		if _, err := nilOAuth.sealJSONWithAAD(map[string]string{"a": "b"}, "aad"); err == nil {
			t.Fatal("nil receiver sealJSONWithAAD must return error")
		}
		var dst map[string]string
		if err := g.openJSONWithAAD("bad token", &dst, "aad"); err == nil {
			t.Fatal("whitespace ciphertext must be rejected")
		}
		if err := g.openJSONWithAAD(strings.Repeat("a", maxOAuthCookieLen+1), &dst, "aad"); err == nil {
			t.Fatal("oversized ciphertext must be rejected")
		}
	})

	t.Run("HandleStart invalid AuthURL return_to and HandleDisconnect", func(t *testing.T) {
		var unconfigured *GoogleOAuth
		rec := httptest.NewRecorder()
		unconfigured.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/start", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unconfigured HandleStart: got %d, want 503", rec.Code)
		}

		for _, badAuthURL := range []string{
			"ftp://auth.example.invalid/authorize",
			"https://user@auth.example.invalid/authorize",
			"https://auth.example.invalid/authorize#frag",
		} {
			bad, err := NewGoogleOAuth(GoogleOAuthConfig{
				ClientID:     "cid",
				ClientSecret: "csec",
				AuthURL:      badAuthURL,
			})
			if err != nil {
				t.Fatalf("NewGoogleOAuth(%s): %v", badAuthURL, err)
			}
			rr := httptest.NewRecorder()
			bad.HandleStart(nil).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/auth/start", nil))
			if rr.Code != http.StatusInternalServerError {
				t.Fatalf("bad AuthURL %q: got %d, want 500", badAuthURL, rr.Code)
			}
		}

		for in, want := range map[string]string{
			"//evil.example":    "/",
			"/\\evil.example":   "/",
			"/host":             "/host",
			"  /host  ":         "/host",
			"/host/":            "/",
			"/host?tab=library": "/",
			"":                  "/",
		} {
			if got := sanitizeReturnTo(in); got != want {
				t.Fatalf("sanitizeReturnTo(%q) = %q, want %q", in, got, want)
			}
		}

		var revoked atomic.Int32
		g.httpClient = &http.Client{
			Transport: r277RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host == "revoke.example.invalid" {
					revoked.Add(1)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
			}),
		}
		validSess, err := g.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "user@example.invalid",
			AccessToken: "tok-to-revoke",
			ExpiresAt:   now.Unix() + 300,
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("seal session: %v", err)
		}
		dreq := httptest.NewRequest(http.MethodPost, "/auth/disconnect", nil)
		dreq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: validSess})
		drec := httptest.NewRecorder()
		g.HandleDisconnect().ServeHTTP(drec, dreq)
		if drec.Code != http.StatusOK {
			t.Fatalf("HandleDisconnect: got %d, want 200", drec.Code)
		}
		if !strings.Contains(drec.Body.String(), `"connected":false`) {
			t.Fatalf("HandleDisconnect unexpected body: %q", drec.Body.String())
		}
		cleared := false
		for _, c := range drec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("HandleDisconnect must clear session cookie")
		}
		if revoked.Load() != 1 {
			t.Fatalf("expected 1 revoke call on disconnect, got %d", revoked.Load())
		}
	})
}

func TestAuthHardenR277StrictJSONAndVerifyMACEdgeCases(t *testing.T) {
	cases := []struct {
		name string
		data string
	}{
		{"array root", `[1,2,3]`},
		{"string root", `"hello"`},
		{"number root", `42`},
		{"null root", `null`},
		{"trailing garbage", `{"a":1} {}`},
		{"duplicate top-level key", `{"a":1,"a":2}`},
		{"invalid utf8", "{\"a\":\"\xff\"}"},
		{"non-canonical key", `{"Access_Token":"x"}`},
		{"truncated object", `{"a":1`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst map[string]any
			if err := decodeStrictJSONObject([]byte(tc.data), []string{"access_token"}, &dst); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}

	signer, err := NewSigner("r277-signer-secret-material-32!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if signer.verifyMAC("payload", "not-hex-at-all") {
		t.Fatal("non-hex MAC must be rejected")
	}
	if signer.verifyMAC("payload", strings.Repeat("aa", sha256.Size-1)) {
		t.Fatal("short hex MAC must be rejected")
	}
	if signer.verifyMAC("payload", strings.Repeat("aa", sha256.Size+1)) {
		t.Fatal("long hex MAC must be rejected")
	}
}

func TestAuthHardenR277ConcurrentIAPOAuthAndSignerRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwkJSON := r277JWKBody(t, "k-race", &priv.PublicKey)
	now := time.Unix(1_700_000_000, 0).UTC()
	var reqNum atomic.Int64
	iap := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/demo",
		AdminEmails:       map[string]struct{}{"admin@example.invalid": {}},
		JWKURL:            "https://keys.example.invalid/jwk",
		ProxySharedSecret: []byte("0123456789abcdef0123456789abcdef"),
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{
		Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			n := reqNum.Add(1)
			if n == 1 {
				return nil, nil
			}
			if n == 2 {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(&r277ErrReader{prefix: []byte(`{`), err: errors.New("eof")}),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(jwkJSON)),
			}, nil
		}),
	}

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-race",
		ClientSecret: "csec-race",
		CookieKey:    []byte("r277-oauth-race-cookie-key-32b!!"),
		AuthURL:      "https://auth.example.invalid/authorize",
		TokenURL:     "https://token.example.invalid/token",
		UserInfoURL:  "https://user.example.invalid/info",
		RevokeURL:    "https://revoke.example.invalid/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	g.httpClient = &http.Client{
		Transport: r277RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
		}),
	}

	signer, err := NewSigner("r277-signer-race-secret-32-bytes")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	validTok := r277SignJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k-race"}, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/demo",
		"sub":   "sub-race",
		"email": "admin@example.invalid",
		"iat":   now.Unix() - 5,
		"exp":   now.Unix() + 300,
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				_, _ = iap.VerifyToken(context.Background(), validTok, now)
				sig := SignProxyAssertion([]byte("0123456789abcdef0123456789abcdef"), validTok, now)
				if !VerifyProxyAssertion([]byte("0123456789abcdef0123456789abcdef"), validTok, sig, now) {
					t.Errorf("VerifyProxyAssertion failed in worker %d", id)
				}

				startRec := httptest.NewRecorder()
				startReq := httptest.NewRequest(http.MethodGet, "/auth/start?return_to="+url.QueryEscape("/host"), nil)
				g.HandleStart(nil).ServeHTTP(startRec, startReq)

				sessStr, err := g.sealJSONWithAAD(GoogleOAuthSession{
					Email:       "user@example.invalid",
					AccessToken: "tok-race",
					ExpiresAt:   now.Unix() + 300,
				}, oauthAADSession)
				if err == nil {
					rr := httptest.NewRequest(http.MethodGet, "/", nil)
					rr.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sessStr})
					_, _ = g.ReadSession(rr)
				}

				ht := signer.SignHostWithTTL("RACE01", time.Minute)
				if role, _, ok := signer.Verify(ht, "RACE01"); !ok || role != RoleHost {
					t.Errorf("Verify(host) failed in worker %d iter %d", id, j)
				}
				pt := signer.SignPlayerWithTTL("RACE01", fmt.Sprintf("p-%d-%d", id, j), time.Minute)
				if role, _, ok := signer.Verify(pt, "RACE01"); !ok || role != RolePlayer {
					t.Errorf("Verify(player) failed in worker %d iter %d", id, j)
				}
			}
		}(i)
	}
	wg.Wait()
}
