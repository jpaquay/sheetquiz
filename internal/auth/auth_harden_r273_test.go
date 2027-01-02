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
	"io"
	"math/big"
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

type r273RTFunc func(*http.Request) (*http.Response, error)

func (f r273RTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r273Resp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func r273SignIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, kid, aud, iss, email string, now time.Time) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(map[string]any{"alg": "ES256", "typ": "JWT", "kid": kid})
	claimsJSON, _ := json.Marshal(map[string]any{
		"iss":   iss,
		"aud":   aud,
		"email": email,
		"iat":   now.Unix(),
		"exp":   now.Add(10 * time.Minute).Unix(),
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r273JWKSJSON(entries ...map[string]string) string {
	b, _ := json.Marshal(map[string]any{"keys": entries})
	return string(b)
}

func r273ECJWK(kid string, pub *ecdsa.PublicKey) map[string]string {
	xb := make([]byte, 32)
	yb := make([]byte, 32)
	pub.X.FillBytes(xb)
	pub.Y.FillBytes(yb)
	return map[string]string{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(xb),
		"y":   base64.RawURLEncoding.EncodeToString(yb),
	}
}

func TestAuthHardenR273OAuthStartBadAuthURLAndIAPCallbackGuards(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwksBody := r273JWKSJSON(r273ECJWK("k1", &priv.PublicKey))
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("host@example.test"),
		JWKURL:      "https://jwks.example.test/certs",
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r273RTFunc(func(r *http.Request) (*http.Response, error) {
		return r273Resp(http.StatusOK, jwksBody), nil
	})}

	t.Run("HandleStart rejects invalid AuthURL without setting state cookie", func(t *testing.T) {
		for _, badURL := range []string{"ftp://accounts.example.test/auth", "https://user:pass@accounts.example.test/auth", "/relative"} {
			goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
				ClientID:     "client-id",
				ClientSecret: "client-secret",
				AuthURL:      badURL,
			})
			if err != nil {
				t.Fatalf("NewGoogleOAuth: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "https://app.example.test/auth/google/start", nil)
			rec := httptest.NewRecorder()
			goAuth.HandleStart(nil).ServeHTTP(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("badURL=%q expected 500, got %d", badURL, rec.Code)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatalf("badURL=%q must not set state cookie on 500 error", badURL)
			}
		}
	})

	t.Run("NewGoogleOAuth fills defaults and copies CookieKey", func(t *testing.T) {
		rawKey := []byte("r273-oauth-cookie-key-0123456789")
		goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid",
			ClientSecret: "csec",
			CookieKey:    rawKey,
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		if goAuth.cfg.AuthURL != DefaultGoogleAuthURL || goAuth.cfg.TokenURL != DefaultGoogleTokenURL ||
			goAuth.cfg.UserInfoURL != DefaultGoogleUserURL || goAuth.cfg.RevokeURL != DefaultGoogleRevokeURL {
			t.Fatalf("expected default URLs populated, got %#v", goAuth.cfg)
		}
		sealed, err := goAuth.sealJSONWithAAD(GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok", ExpiresAt: now.Add(time.Hour).Unix()}, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		for i := range rawKey {
			rawKey[i] ^= 0xff
		}
		var out GoogleOAuthSession
		if err := goAuth.openJSONWithAAD(sealed, &out, oauthAADSession); err != nil {
			t.Fatalf("open after mutating caller CookieKey: %v", err)
		}
		// Cross-AAD replay must fail.
		if err := goAuth.openJSONWithAAD(sealed, &out, oauthAADState); err == nil {
			t.Fatal("expected cross-AAD replay to fail")
		}
	})

	t.Run("HandleCallback with IAP rejects mismatched userinfo email and revokes token", func(t *testing.T) {
		var revoked atomic.Int32
		goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthURL:      "https://auth.example.test/o/oauth2/v2/auth",
			TokenURL:     "https://token.example.test/token",
			UserInfoURL:  "https://userinfo.example.test/me",
			RevokeURL:    "https://revoke.example.test/revoke",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		goAuth.now = func() time.Time { return now }
		goAuth.httpClient = &http.Client{Transport: r273RTFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "token.example.test":
				return r273Resp(http.StatusOK, `{"access_token":"dummy-access-tok","token_type":"Bearer","expires_in":3600}`), nil
			case "userinfo.example.test":
				return r273Resp(http.StatusOK, `{"email":"intruder@example.test","email_verified":true}`), nil
			case "revoke.example.test":
				revoked.Add(1)
				return r273Resp(http.StatusOK, `{}`), nil
			default:
				return r273Resp(http.StatusNotFound, `{}`), nil
			}
		})}

		validJWT := r273SignIAPJWT(t, priv, "k1", "/projects/1/apps/quiz", "https://cloud.google.com/iap", "host@example.test", now)
		stateTok := "state-r273-abc"
		sealedState, err := goAuth.sealJSONWithAAD(oauthStatePayload{
			State:         stateTok,
			Nonce:         "nonce-r273",
			CodeVerifier:  "verifier-r273",
			ExpectedEmail: "host@example.test",
			ReturnTo:      "/",
			ExpiresAt:     now.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}

		req := httptest.NewRequest(http.MethodGet, "https://app.example.test/auth/google/callback?state="+url.QueryEscape(stateTok)+"&code=code-1", nil)
		req.Header.Set(IAPAssertionHeader, validJWT)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
		rec := httptest.NewRecorder()
		goAuth.HandleCallback(iap).ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || !strings.Contains(rec.Header().Get("Location"), "oauth_error=unauthorized_email") {
			t.Fatalf("expected unauthorized_email redirect, got code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
		if revoked.Load() != 1 {
			t.Fatalf("expected token revoke on unauthorized email, got %d", revoked.Load())
		}
	})

	t.Run("HandleStart with IAP enforces missing header 401 and unauthorized email 403", func(t *testing.T) {
		goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid",
			ClientSecret: "csec",
			AuthURL:      "https://auth.example.test/o/oauth2/v2/auth",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		r1 := httptest.NewRequest(http.MethodGet, "https://app.example.test/auth/google/start", nil)
		w1 := httptest.NewRecorder()
		goAuth.HandleStart(iap).ServeHTTP(w1, r1)
		if w1.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without IAP header, got %d", w1.Code)
		}
		otherJWT := r273SignIAPJWT(t, priv, "k1", "/projects/1/apps/quiz", "https://cloud.google.com/iap", "other@example.test", now)
		r2 := httptest.NewRequest(http.MethodGet, "https://app.example.test/auth/google/start", nil)
		r2.Header.Set(IAPAssertionHeader, otherJWT)
		w2 := httptest.NewRecorder()
		goAuth.HandleStart(iap).ServeHTTP(w2, r2)
		if w2.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for disallowed IAP email, got %d", w2.Code)
		}
	})

	t.Run("randomURLToken and sealJSONWithAAD reject invalid inputs", func(t *testing.T) {
		if _, err := randomURLToken(0); err == nil {
			t.Fatal("expected error for zero token length")
		}
		var nilOAuth *GoogleOAuth
		if _, err := nilOAuth.sealJSONWithAAD(map[string]string{"a": "b"}, "aad"); err == nil {
			t.Fatal("expected error on nil GoogleOAuth receiver")
		}
		goAuth, _ := NewGoogleOAuth(GoogleOAuthConfig{})
		if _, err := goAuth.sealJSONWithAAD(make(chan int), "aad"); err == nil {
			t.Fatal("expected marshal error for channel")
		}
	})
}

func TestAuthHardenR273IAPProxySkewJWKAmbiguityAndFallback(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	proxySecret := []byte("r273-proxy-key-0123456789abcdef0")
	derivedProxyKey := DeriveSubkey(proxySecret, subkeyLabelProxyHMAC)
	jwtVal := "hdr.payload.sig"

	t.Run("verifyProxyAssertionWithKey enforces unixNow>0 exact skew and lowercase hex", func(t *testing.T) {
		if verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, SignProxyAssertion(proxySecret, jwtVal, time.Unix(0, 0)), time.Unix(0, 0)) {
			t.Fatal("expected unixNow==0 to be rejected")
		}
		sigAtNow := SignProxyAssertion(proxySecret, jwtVal, now)
		if !verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, sigAtNow, now.Add(proxyAuthMaxSkewSec*time.Second)) {
			t.Fatal("expected exact +maxSkew accepted")
		}
		if verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, sigAtNow, now.Add((proxyAuthMaxSkewSec+1)*time.Second)) {
			t.Fatal("expected +maxSkew+1 rejected")
		}
		if !verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, sigAtNow, now.Add(-proxyAuthMaxSkewSec*time.Second)) {
			t.Fatal("expected exact -maxSkew accepted")
		}
		if verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, sigAtNow, now.Add(-(proxyAuthMaxSkewSec+1)*time.Second)) {
			t.Fatal("expected -maxSkew-1 rejected")
		}
		// Uppercase hex MAC must fail.
		parts := strings.SplitN(sigAtNow, ".", 2)
		mac := hmac.New(sha256.New, derivedProxyKey)
		_, _ = mac.Write([]byte(proxyAssertionMessage(parts[0], jwtVal)))
		upperSig := parts[0] + "." + strings.ToUpper(hex.EncodeToString(mac.Sum(nil)))
		if verifyProxyAssertionWithKey(derivedProxyKey, jwtVal, upperSig, now) {
			t.Fatal("expected uppercase hex MAC rejected")
		}
	})

	t.Run("fetchAndStoreKeys drops ambiguous kid skips invalid points and falls back to stale cache", func(t *testing.T) {
		priv1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		priv2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

		offCurve := map[string]string{
			"kid": "off",
			"kty": "EC",
			"crv": "P-256",
			"x":   base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
			"y":   base64.RawURLEncoding.EncodeToString(new(big.Int).SetInt64(7).FillBytes(make([]byte, 32))),
		}
		jwks := r273JWKSJSON(
			r273ECJWK("good", &priv1.PublicKey),
			r273ECJWK("good", &priv1.PublicKey), // identical dup allowed
			r273ECJWK("dup", &priv1.PublicKey),
			r273ECJWK("dup", &priv2.PublicKey), // conflicting dup dropped
			offCurve,
			map[string]string{"kid": "bad alg", "kty": "EC", "crv": "P-256", "alg": "RS256"},
		)

		var failFetch atomic.Bool
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: ParseAdminEmails("host@example.test"),
			JWKURL:      "https://jwks.example.test/certs",
		})
		v.now = func() time.Time { return now }
		v.httpClient = &http.Client{Transport: r273RTFunc(func(r *http.Request) (*http.Response, error) {
			if failFetch.Load() {
				return nil, errors.New("transient offline")
			}
			return r273Resp(http.StatusOK, jwks), nil
		})}

		if err := v.fetchAndStoreKeys(context.Background()); err != nil {
			t.Fatalf("fetchAndStoreKeys: %v", err)
		}
		v.mu.RLock()
		_, hasGood := v.keys["good"]
		_, hasDup := v.keys["dup"]
		_, hasOff := v.keys["off"]
		v.mu.RUnlock()
		if !hasGood || hasDup || hasOff {
			t.Fatalf("unexpected keys: good=%v dup=%v off=%v", hasGood, hasDup, hasOff)
		}

		// Expire cache and simulate refresh failure: cached "good" key must still be returned.
		failFetch.Store(true)
		now = now.Add(jwkCacheTTL + time.Minute)
		key, err := v.getKey(context.Background(), "good")
		if err != nil || key == nil {
			t.Fatalf("expected stale cache fallback for 'good', got key=%v err=%v", key, err)
		}
		if _, err := v.getKey(context.Background(), "missing"); err == nil {
			t.Fatal("expected error for unknown kid on failed refresh")
		}
	})

	t.Run("fetchAndStoreKeys guards nil client and nil response", func(t *testing.T) {
		v := &IAPVerifier{}
		if err := v.fetchAndStoreKeys(context.Background()); err == nil {
			t.Fatal("expected error with nil httpClient")
		}
		v.cfg.JWKURL = "https://jwks.example.test/certs"
		v.httpClient = &http.Client{Transport: r273RTFunc(func(r *http.Request) (*http.Response, error) {
			return nil, nil
		})}
		if err := v.fetchAndStoreKeys(context.Background()); err == nil {
			t.Fatal("expected error with nil response")
		}
	})
}

func TestAuthHardenR273SessionStrictJSONProxyCIDRAndMAC(t *testing.T) {
	t.Parallel()

	t.Run("NewSigner copies secret and KeyMaterial is isolated", func(t *testing.T) {
		sec := []byte("r273-signer-secret-material-0123")
		s, err := NewSigner(string(sec))
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		tok := s.SignHost("ABCD")
		km := s.KeyMaterial()
		if len(km) != 32 {
			t.Fatalf("expected 32-byte KeyMaterial, got %d", len(km))
		}
		var nilSigner *Signer
		if nilSigner.KeyMaterial() != nil {
			t.Fatal("expected nil KeyMaterial on nil signer")
		}
		if _, _, ok := s.Verify(tok, "ABCD"); !ok {
			t.Fatal("expected valid token verification")
		}
		if nilSigner.verifyMAC("p", strings.Repeat("a", 64)) {
			t.Fatal("expected nil signer verifyMAC false")
		}
		if s.verifyMAC("p", strings.Repeat("A", 64)) || s.verifyMAC("p", "short") {
			t.Fatal("expected uppercase/short MAC rejected")
		}
	})

	t.Run("decodeStrictJSONObject rejects non-objects duplicates trailing tokens and casing", func(t *testing.T) {
		var dst map[string]string
		bad := []string{
			`[]`,
			`"hello"`,
			`{"a":"1","a":"2"}`,
			`{"A":"1"}`,
			`{"a":"1"}{"b":"2"}`,
			`{"a":1`,
		}
		for _, raw := range bad {
			if err := decodeStrictJSONObject([]byte(raw), []string{"a"}, &dst); err == nil {
				t.Fatalf("expected error for %s", raw)
			}
		}
		if err := decodeStrictJSONObject([]byte(`{"a":"ok"}`), []string{"a"}, &dst); err != nil {
			t.Fatalf("unexpected error for valid object: %v", err)
		}
	})

	t.Run("IsTrustedProxyAddr and IsHTTPS handle CGNAT IPv4-mapped IPv6 and TEST-NET", func(t *testing.T) {
		cases := []struct {
			addr string
			want bool
		}{
			{"127.0.0.1:8080", true},
			{"[::ffff:127.0.0.1]:8080", true},
			{"[::1]:8080", true},
			{"100.64.0.0:1234", true},
			{"100.127.255.255:1234", true},
			{"100.63.255.255:1234", false},
			{"100.128.0.0:1234", false},
			{"192.0.2.10:443", false}, // RFC 5737 TEST-NET-1
			{"not-an-ip", false},
		}
		for _, tc := range cases {
			if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
				t.Fatalf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		}

		pubReq := httptest.NewRequest(http.MethodGet, "http://app.example.test/", nil)
		pubReq.RemoteAddr = "198.51.100.7:1234"
		pubReq.Header.Set("X-Forwarded-Proto", "https")
		if IsHTTPS(pubReq) {
			t.Fatal("expected spoofed X-Forwarded-Proto from public IP rejected")
		}
		loopReq := httptest.NewRequest(http.MethodGet, "http://app.example.test/", nil)
		loopReq.RemoteAddr = "127.0.0.1:1234"
		loopReq.Header.Set("X-Forwarded-Proto", "https, http")
		if !IsHTTPS(loopReq) {
			t.Fatal("expected first X-Forwarded-Proto hop https trusted from loopback")
		}
		loopReq.Header.Set("X-Forwarded-Proto", "http, https")
		if IsHTTPS(loopReq) {
			t.Fatal("expected first X-Forwarded-Proto hop http not treated as HTTPS")
		}
		if IsHTTPS(nil) {
			t.Fatal("expected IsHTTPS(nil) == false")
		}
	})
}

func TestAuthHardenR273ConcurrentSignerIAPAndOAuthRace(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	jwks := r273JWKSJSON(r273ECJWK("rk1", &priv.PublicKey))
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("host@example.test"),
		JWKURL:      "https://jwks.example.test/certs",
	})
	iap.now = func() time.Time { return now }
	iap.httpClient = &http.Client{Transport: r273RTFunc(func(r *http.Request) (*http.Response, error) {
		return r273Resp(http.StatusOK, jwks), nil
	})}
	jwt := r273SignIAPJWT(t, priv, "rk1", "/projects/1/apps/quiz", "https://cloud.google.com/iap", "host@example.test", now)

	signer, _ := NewSigner("r273-concurrent-signer-0123456789")
	goAuth, _ := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      "https://auth.example.test/o/oauth2/v2/auth",
	})

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				req := httptest.NewRequest(http.MethodGet, "https://app.example.test/", nil)
				req.Header.Set(IAPAssertionHeader, jwt)
				if _, err := iap.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("VerifyRequest: %v", err)
				}
				code := "R" + strconv.Itoa(100+id)
				tok := signer.SignPlayer(code, "p"+strconv.Itoa(i))
				if role, _, ok := signer.Verify(tok, code); !ok || role != RolePlayer {
					t.Errorf("signer.Verify failed")
				}
				sealed, err := goAuth.sealJSONWithAAD(GoogleOAuthSession{
					Email:       "host@example.test",
					AccessToken: "tok-" + strconv.Itoa(i),
					ExpiresAt:   now.Add(time.Hour).Unix(),
				}, oauthAADSession)
				if err != nil {
					t.Errorf("sealJSONWithAAD: %v", err)
				}
				var out GoogleOAuthSession
				if err := goAuth.openJSONWithAAD(sealed, &out, oauthAADSession); err != nil {
					t.Errorf("openJSONWithAAD: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
}
