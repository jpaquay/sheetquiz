package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r271AuthRTFunc func(*http.Request) (*http.Response, error)

func (f r271AuthRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r271AuthResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func r271MakeProxyHeader(secret []byte, ts int64, iapJWT string) string {
	tsStr := strconv.FormatInt(ts, 10)
	mac := hmac.New(sha256.New, DeriveSubkey(secret, subkeyLabelProxyHMAC))
	_, _ = mac.Write([]byte(proxyAssertionMessage(tsStr, iapJWT)))
	return tsStr + "." + hex.EncodeToString(mac.Sum(nil))
}

func r271NewTestOAuth(t *testing.T, rt http.RoundTripper) *GoogleOAuth {
	t.Helper()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r271",
		ClientSecret: "client-secret-r271",
		CookieKey:    []byte("0123456789abcdef0123456789abcdef"),
		TokenURL:     "https://oauth.example.test/token",
		UserInfoURL:  "https://oauth.example.test/userinfo",
		RevokeURL:    "https://oauth.example.test/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	if rt != nil {
		g.httpClient = &http.Client{Transport: rt}
	}
	return g
}

func TestAuthHardenR271OAuthUserInfoOversizeAndStrictJSON(t *testing.T) {
	const limit = 256 << 10

	// Oversized valid JSON padded with trailing spaces must return explicit "too large" error.
	oversized := `{"email":"user@example.test","email_verified":true}` + strings.Repeat(" ", limit)
	g := r271NewTestOAuth(t, r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		return r271AuthResp(http.StatusOK, oversized), nil
	}))
	if _, err := g.fetchUserEmail(context.Background(), "tok-r271"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected oversized userinfo error, got %v", err)
	}

	// Exact boundary (256 KiB) valid JSON must succeed even with nil context.
	baseJSON := `{"email":"USER@EXAMPLE.TEST","email_verified":true}`
	exact := baseJSON + strings.Repeat(" ", limit-len(baseJSON))
	g.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		return r271AuthResp(http.StatusOK, exact), nil
	})}
	email, err := g.fetchUserEmail(nil, "tok-r271")
	if err != nil || email != "user@example.test" {
		t.Fatalf("expected exact-limit userinfo success, got email=%q err=%v", email, err)
	}

	// Strict JSON rejects duplicate keys, non-canonical key casing, trailing data, and unverified email.
	badPayloads := []string{
		`{"email":"a@example.test","email":"b@example.test","email_verified":true}`,
		`{"Email":"a@example.test","email_verified":true}`,
		`{"email":"a@example.test","email_verified":true} {}`,
		`{"email":"a@example.test","email_verified":false}`,
		`{"email":"not-an-email","email_verified":true}`,
	}
	for _, body := range badPayloads {
		g.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
			return r271AuthResp(http.StatusOK, body), nil
		})}
		if _, err := g.fetchUserEmail(context.Background(), "tok-r271"); err == nil {
			t.Errorf("expected fetchUserEmail error for payload %q", body)
		}
	}

	// Nil receiver guard.
	var nilOAuth *GoogleOAuth
	if _, err := nilOAuth.fetchUserEmail(context.Background(), "tok"); err == nil {
		t.Fatal("expected error from nil GoogleOAuth.fetchUserEmail")
	}
}

func TestAuthHardenR271OAuthExchangeAndRevokeErrorGuards(t *testing.T) {
	var revokeCalls atomic.Int32
	g := r271NewTestOAuth(t, r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/revoke" {
			revokeCalls.Add(1)
			return r271AuthResp(http.StatusBadRequest, `{}`), nil
		}
		return r271AuthResp(http.StatusOK, `{"access_token":"tok-ok","token_type":"Bearer","expires_in":3600}`+strings.Repeat(" ", 1<<20)), nil
	}))

	// Token response >1 MiB rejected.
	if _, err := g.exchangeCode(nil, "code", "https://app.example.test/cb", "ver"); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected oversized token response error, got %v", err)
	}

	// Unsupported token_type, unsafe control char, empty access_token, and oversized id_token rejected.
	cases := []string{
		`{"access_token":"","token_type":"Bearer"}`,
		`{"access_token":"tok-ok","token_type":"MAC"}`,
		`{"access_token":"tok\nline","token_type":"Bearer"}`,
		fmt.Sprintf(`{"access_token":"tok-ok","token_type":"Bearer","id_token":"%s"}`, strings.Repeat("a", maxOAuthIDTokenLen+1)),
	}
	for _, body := range cases {
		g.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
			return r271AuthResp(http.StatusOK, body), nil
		})}
		if _, err := g.exchangeCode(context.Background(), "code", "https://app.example.test/cb", "ver"); err == nil {
			t.Errorf("expected exchangeCode error for body len=%d", len(body))
		}
	}

	// Revoke guards: empty/unsafe/oversized tokens skip outbound request; valid token sends revoke and surfaces non-200.
	g.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		revokeCalls.Add(1)
		return r271AuthResp(http.StatusBadRequest, `{}`), nil
	})}
	g.revokeTokenBestEffort(nil, "   ")
	g.revokeTokenBestEffort(nil, "bad\x7ftok")
	g.revokeTokenBestEffort(nil, strings.Repeat("t", maxOAuthAccessTokenLen+1))
	if got := revokeCalls.Load(); got != 0 {
		t.Fatalf("expected 0 revoke calls for invalid tokens, got %d", got)
	}
	if err := g.revokeToken(nil, "valid-tok"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("expected revoke status 400 error, got %v", err)
	}
	if got := revokeCalls.Load(); got != 1 {
		t.Fatalf("expected 1 revoke call, got %d", got)
	}
	if err := g.revokeToken(context.Background(), "   "); err != nil {
		t.Fatalf("expected nil error for empty revoke token, got %v", err)
	}
	var nilOAuth *GoogleOAuth
	if _, err := nilOAuth.exchangeCode(context.Background(), "c", "r", "v"); err == nil {
		t.Fatal("expected error from nil GoogleOAuth.exchangeCode")
	}
	if err := nilOAuth.revokeToken(context.Background(), "tok"); err == nil {
		t.Fatal("expected error from nil GoogleOAuth.revokeToken")
	}
}

func TestAuthHardenR271IAPProxyAssertionAndKeyCacheEdges(t *testing.T) {
	secret := []byte("r271-proxy-secret-value-0123456789")
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	now := time.Unix(1800000000, 0).UTC()
	jwt := "hdr.payload.sig"

	// Exact skew bounds pass; skew+1 fails.
	for _, delta := range []int64{-proxyAuthMaxSkewSec, 0, proxyAuthMaxSkewSec} {
		hdr := r271MakeProxyHeader(secret, now.Unix()+delta, jwt)
		if !verifyProxyAssertionWithKey(proxyKey, jwt, hdr, now) {
			t.Errorf("expected delta=%d to pass", delta)
		}
	}
	for _, delta := range []int64{-proxyAuthMaxSkewSec - 1, proxyAuthMaxSkewSec + 1} {
		hdr := r271MakeProxyHeader(secret, now.Unix()+delta, jwt)
		if verifyProxyAssertionWithKey(proxyKey, jwt, hdr, now) {
			t.Errorf("expected delta=%d to fail", delta)
		}
	}

	// Leading-zero timestamp, uppercase hex, empty key, non-positive now, unsafe JWT rune, oversized values fail.
	validHdr := r271MakeProxyHeader(secret, now.Unix(), jwt)
	parts := strings.Split(validHdr, ".")
	if verifyProxyAssertionWithKey(nil, jwt, validHdr, now) {
		t.Error("expected empty proxyKey to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, "0"+validHdr, now) {
		t.Error("expected leading-zero timestamp to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, parts[0]+"."+strings.ToUpper(parts[1]), now) {
		t.Error("expected uppercase hex MAC to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, validHdr, time.Unix(0, 0)) {
		t.Error("expected non-positive now to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, "hdr.pay\x7f.sig", validHdr, now) {
		t.Error("expected unsafe rune in JWT to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, strings.Repeat("a", maxIAPTokenLen+1), validHdr, now) {
		t.Error("expected oversized JWT to fail")
	}
	if verifyProxyAssertionWithKey(proxyKey, jwt, strings.Repeat("a", maxProxyAuthLen+1), now) {
		t.Error("expected oversized proxy header to fail")
	}

	// JWK parsing rejects ambiguous duplicate kids, off-curve points, invalid base64, and >32-byte coordinates.
	k1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey k1: %v", err)
	}
	k2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey k2: %v", err)
	}
	enc := func(n *big.Int) string {
		b := n.Bytes()
		return base64.RawURLEncoding.EncodeToString(b)
	}
	over32 := base64.RawURLEncoding.EncodeToString(make([]byte, 33))
	jwksJSON, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{"kid": "ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": enc(k1.X), "y": enc(k1.Y)},
			{"kid": "ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": enc(k2.X), "y": enc(k2.Y)},
			{"kid": "offcurve", "kty": "EC", "crv": "P-256", "x": enc(big.NewInt(1)), "y": enc(big.NewInt(2))},
			{"kid": "badb64", "kty": "EC", "crv": "P-256", "x": "!!!", "y": enc(k1.Y)},
			{"kid": "over32", "kty": "EC", "crv": "P-256", "x": over32, "y": enc(k1.Y)},
			{"kid": "good", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": enc(k1.X), "y": enc(k1.Y)},
		},
	})

	var failFetch atomic.Bool
	curTime := now
	var timeMu sync.Mutex
	v := NewIAPVerifier(IAPConfig{
		Audience: "/projects/1/apps/r271",
		JWKURL:   "https://jwk.example.test/keys",
	})
	v.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		if failFetch.Load() {
			return nil, errors.New("transient offline")
		}
		return r271AuthResp(http.StatusOK, string(jwksJSON)), nil
	})}
	v.now = func() time.Time {
		timeMu.Lock()
		defer timeMu.Unlock()
		return curTime
	}

	if _, err := (*IAPVerifier)(nil).getKey(context.Background(), "good"); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nil getKey got %v", err)
	}
	gotKey, err := v.getKey(context.Background(), "good")
	if err != nil || gotKey.X.Cmp(k1.X) != 0 {
		t.Fatalf("expected valid key 'good', got err=%v", err)
	}
	for _, badKid := range []string{"ambig", "offcurve", "badb64", "over32"} {
		if _, err := v.getKey(context.Background(), badKid); !errors.Is(err, ErrIAPUnknownKey) {
			t.Errorf("kid=%q: expected ErrIAPUnknownKey, got %v", badKid, err)
		}
	}

	// Expire cache and simulate transient fetch failure: cached key must still be returned.
	failFetch.Store(true)
	timeMu.Lock()
	curTime = curTime.Add(jwkCacheTTL + time.Minute)
	timeMu.Unlock()
	fallbackKey, err := v.getKey(context.Background(), "good")
	if err != nil || fallbackKey.X.Cmp(k1.X) != 0 {
		t.Fatalf("expected stale cache fallback on refresh error, got err=%v", err)
	}
}

func TestAuthHardenR271ConcurrentOAuthUserInfoIAPAndSignerRace(t *testing.T) {
	signer, err := NewSigner("r271-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwksJSON, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{
				"kid": "k-r271",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(key.X.Bytes()),
				"y":   base64.RawURLEncoding.EncodeToString(key.Y.Bytes()),
			},
		},
	})
	var jwkFetches atomic.Int32
	v := NewIAPVerifier(IAPConfig{
		Audience: "/projects/1/apps/r271",
		JWKURL:   "https://jwk.example.test/r271",
	})
	v.httpClient = &http.Client{Transport: r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		jwkFetches.Add(1)
		time.Sleep(10 * time.Millisecond)
		return r271AuthResp(http.StatusOK, string(jwksJSON)), nil
	})}

	g := r271NewTestOAuth(t, r271AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/token" {
			return r271AuthResp(http.StatusOK, `{"access_token":"tok-r271","token_type":"Bearer","expires_in":3600}`), nil
		}
		return r271AuthResp(http.StatusOK, `{"email":"tester@example.test","email_verified":true}`), nil
	}))

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				tok := signer.SignHost("R271")
				role, _, ok := signer.Verify(tok, "R271")
				if !ok || role != RoleHost {
					t.Errorf("Verify failed for worker %d: role=%q ok=%v", i, role, ok)
				}
				if _, err := g.fetchUserEmail(context.Background(), "tok-r271"); err != nil {
					t.Errorf("fetchUserEmail failed: %v", err)
				}
				if j == 0 && i == 0 {
					cctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
					_, _ = v.getKey(cctx, "k-r271")
					cancel()
				}
				if _, err := v.getKey(context.Background(), "k-r271"); err != nil {
					t.Errorf("getKey failed: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	if got := jwkFetches.Load(); got != 1 {
		t.Fatalf("expected singleflight JWK fetch count=1, got %d", got)
	}
}
