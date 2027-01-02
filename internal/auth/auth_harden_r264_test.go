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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type r264RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r264RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r264SignES256JWT(t *testing.T, priv *ecdsa.PrivateKey, headerJSON, claimsJSON string) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	c := base64.RawURLEncoding.EncodeToString([]byte(claimsJSON))
	input := h + "." + c
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r264JWKSBody(kid string, pub *ecdsa.PublicKey) string {
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	b, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{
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
	return string(b)
}

func TestAuthHardenR264OAuthStartCallbackIAPAndRevokeEdges(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	fixedNow := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	jwks := r264JWKSBody("kid-r264", &priv.PublicKey)
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/100/apps/demo",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwks.example.test/keys",
	})
	iap.httpClient = &http.Client{Transport: r264RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(jwks)),
		}, nil
	})}
	iap.now = func() time.Time { return fixedNow }

	// Empty CookieKey generates a valid random AES-GCM key.
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "r264-cid",
		ClientSecret: "r264-csec",
		AuthURL:      "https://oauth.example.test/auth",
		TokenURL:     "https://oauth.example.test/token",
		UserInfoURL:  "https://oauth.example.test/userinfo",
		RevokeURL:    "https://oauth.example.test/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth empty CookieKey: %v", err)
	}
	oauth.now = func() time.Time { return fixedNow }

	t.Run("seal and open round-trip plus nil receiver and invalid token length", func(t *testing.T) {
		sealed, err := oauth.sealJSONWithAAD(map[string]string{"k": "v"}, "aad-r264")
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		var dst map[string]string
		if err := oauth.openJSONWithAAD(sealed, &dst, "aad-r264"); err != nil || dst["k"] != "v" {
			t.Fatalf("openJSONWithAAD=(%v,%v), want k=v", dst, err)
		}
		var nilOAuth *GoogleOAuth
		if _, err := nilOAuth.sealJSONWithAAD(map[string]string{"k": "v"}, "a"); err == nil {
			t.Fatal("nil GoogleOAuth sealJSONWithAAD must fail")
		}
		if err := nilOAuth.revokeToken(context.Background(), "tok"); err == nil {
			t.Fatal("nil GoogleOAuth revokeToken must fail")
		}
		if _, err := nilOAuth.exchangeCode(context.Background(), "c", "r", "v"); err == nil {
			t.Fatal("nil GoogleOAuth exchangeCode must fail")
		}
		if _, err := nilOAuth.fetchUserEmail(context.Background(), "tok"); err == nil {
			t.Fatal("nil GoogleOAuth fetchUserEmail must fail")
		}
		if _, err := randomURLToken(0); err == nil {
			t.Fatal("randomURLToken(0) must fail")
		}
		if _, err := randomURLToken(-5); err == nil {
			t.Fatal("randomURLToken(-5) must fail")
		}
	})

	t.Run("HandleStart enforces IAP auth and rejects unsafe AuthURL", func(t *testing.T) {
		// Missing IAP header -> 401.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
		oauth.HandleStart(iap)(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("missing IAP status=%d, want 401", rec.Code)
		}

		// Valid JWT for non-allowlisted user -> 403.
		unauthJWT := r264SignES256JWT(t, priv,
			`{"alg":"ES256","kid":"kid-r264"}`,
			`{"iss":"https://cloud.google.com/iap","aud":"/projects/100/apps/demo","sub":"u1","email":"other@example.test","iat":1772445590,"exp":1772445660}`,
		)
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
		req2.Header.Set(IAPAssertionHeader, unauthJWT)
		oauth.HandleStart(iap)(rec2, req2)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("unauthorized email status=%d, want 403", rec2.Code)
		}

		// Valid admin JWT -> 302 with login_hint.
		adminJWT := r264SignES256JWT(t, priv,
			`{"alg":"ES256","kid":"kid-r264"}`,
			`{"iss":"https://cloud.google.com/iap","aud":"/projects/100/apps/demo","sub":"a1","email":"admin@example.test","iat":1772445590,"exp":1772445660}`,
		)
		rec3 := httptest.NewRecorder()
		req3 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start?return_to=/host", nil)
		req3.Header.Set(IAPAssertionHeader, adminJWT)
		oauth.HandleStart(iap)(rec3, req3)
		if rec3.Code != http.StatusFound {
			t.Fatalf("admin start status=%d, want 302", rec3.Code)
		}
		loc, err := url.Parse(rec3.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		if loc.Query().Get("login_hint") != "admin@example.test" || loc.Query().Get("prompt") != "" {
			t.Fatalf("expected login_hint without prompt, got %s", loc.RawQuery)
		}

		// Invalid AuthURL with userinfo -> 500.
		badOAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "r264-cid",
			ClientSecret: "r264-csec",
			AuthURL:      "https://user:pass@oauth.example.test/auth",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth bad AuthURL: %v", err)
		}
		rec4 := httptest.NewRecorder()
		req4 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
		badOAuth.HandleStart(nil)(rec4, req4)
		if rec4.Code != http.StatusInternalServerError {
			t.Fatalf("unsafe AuthURL status=%d, want 500", rec4.Code)
		}
	})

	t.Run("HandleCallback handles duplicate state/code and IAP mismatch", func(t *testing.T) {
		sealedState, err := oauth.sealJSONWithAAD(oauthStatePayload{
			State:         "st-r264",
			Nonce:         "nc-r264",
			CodeVerifier:  "cv-r264",
			ExpectedEmail: "admin@example.test",
			ReturnTo:      "/host",
			ExpiresAt:     fixedNow.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		stateCookie := &http.Cookie{Name: oauthStateCookieName, Value: sealedState}

		// Duplicate state query param.
		r1 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st-r264&state=evil&code=abc", nil)
		r1.AddCookie(stateCookie)
		w1 := httptest.NewRecorder()
		oauth.HandleCallback(nil)(w1, r1)
		if w1.Header().Get("Location") != "/host?oauth_error=state_mismatch" {
			t.Fatalf("dup state loc=%q", w1.Header().Get("Location"))
		}

		// Duplicate code query param.
		r2 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st-r264&code=a&code=b", nil)
		r2.AddCookie(stateCookie)
		w2 := httptest.NewRecorder()
		oauth.HandleCallback(nil)(w2, r2)
		if w2.Header().Get("Location") != "/host?oauth_error=invalid_code" {
			t.Fatalf("dup code loc=%q", w2.Header().Get("Location"))
		}

		// Missing IAP header during callback -> 401.
		r3 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st-r264&code=abc", nil)
		r3.AddCookie(stateCookie)
		w3 := httptest.NewRecorder()
		oauth.HandleCallback(iap)(w3, r3)
		if w3.Code != http.StatusUnauthorized {
			t.Fatalf("callback missing IAP status=%d, want 401", w3.Code)
		}

		// State cookie always cleared even when missing.
		r4 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback", nil)
		w4 := httptest.NewRecorder()
		oauth.HandleCallback(nil)(w4, r4)
		var cleared bool
		for _, c := range w4.Result().Cookies() {
			if c.Name == oauthStateCookieName && c.MaxAge < 0 && c.HttpOnly && c.SameSite == http.SameSiteLaxMode {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("expected state cookie to be cleared on missing state callback")
		}
	})
}

func TestAuthHardenR264IAPProxySkewAndJWKCooldownEdges(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	master := []byte("r264-proxy-hmac-master-secret!!!")
	jwt := "hdr.pay.sig"
	sig := SignProxyAssertion(master, jwt, now)
	if sig == "" {
		t.Fatal("expected proxy signature")
	}

	// Exact +60s and -60s skew accepted; +61s and -61s rejected.
	if !VerifyProxyAssertion(master, jwt, sig, now.Add(60*time.Second)) {
		t.Fatal("expected +60s skew to be accepted")
	}
	if !VerifyProxyAssertion(master, jwt, sig, now.Add(-60*time.Second)) {
		t.Fatal("expected -60s skew to be accepted")
	}
	if VerifyProxyAssertion(master, jwt, sig, now.Add(61*time.Second)) {
		t.Fatal("expected +61s skew to be rejected")
	}
	if VerifyProxyAssertion(master, jwt, sig, now.Add(-61*time.Second)) {
		t.Fatal("expected -61s skew to be rejected")
	}
	// Uppercase hex MAC and zero timestamp rejected.
	if VerifyProxyAssertion(master, jwt, strings.ToUpper(sig), now) {
		t.Fatal("expected uppercase proxy MAC to be rejected")
	}
	if VerifyProxyAssertion(master, jwt, sig, time.Unix(0, 0)) {
		t.Fatal("expected unix epoch 0 to be rejected")
	}

	// When keys cache is empty and refresh fails, getKey returns the refresh error (not ErrIAPUnknownKey).
	refreshErr := errors.New("offline-jwks-503")
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/a",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwks.example.test/keys",
	})
	v.httpClient = &http.Client{Transport: r264RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("unavailable")),
		}, nil
	})}
	v.now = func() time.Time { return now }
	if _, err := v.getKey(context.Background(), "kid-missing"); err == nil || errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("expected refresh error when cache empty, got %v", err)
	}
	_ = refreshErr

	// Duplicate identical kid is retained; duplicate differing kid is dropped as ambiguous.
	privA, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	privB, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	enc := func(b *ecdsa.PublicKey) (string, string) {
		x := make([]byte, 32)
		y := make([]byte, 32)
		b.X.FillBytes(x)
		b.Y.FillBytes(y)
		return base64.RawURLEncoding.EncodeToString(x), base64.RawURLEncoding.EncodeToString(y)
	}
	ax, ay := enc(&privA.PublicKey)
	bx, by := enc(&privB.PublicKey)
	jwksMixed, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{
			{"kid": "same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": ax, "y": ay},
			{"kid": "same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": ax, "y": ay},
			{"kid": "ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": ax, "y": ay},
			{"kid": "ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": bx, "y": by},
			{"kid": "wrong-use", "kty": "EC", "crv": "P-256", "use": "enc", "alg": "ES256", "x": ax, "y": ay},
			{"kid": "wrong-alg", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "RS256", "x": ax, "y": ay},
		},
	})
	v2 := NewIAPVerifier(IAPConfig{
		Required: true,
		JWKURL:   "https://jwks.example.test/mixed",
	})
	v2.httpClient = &http.Client{Transport: r264RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(bytes.NewReader(jwksMixed)),
		}, nil
	})}
	v2.now = func() time.Time { return now }
	if err := v2.fetchAndStoreKeys(context.Background()); err != nil {
		t.Fatalf("fetchAndStoreKeys: %v", err)
	}
	v2.mu.RLock()
	_, hasSame := v2.keys["same"]
	_, hasAmbig := v2.keys["ambig"]
	_, hasWrongUse := v2.keys["wrong-use"]
	_, hasWrongAlg := v2.keys["wrong-alg"]
	v2.mu.RUnlock()
	if !hasSame || hasAmbig || hasWrongUse || hasWrongAlg {
		t.Fatalf("unexpected keys kept: same=%v ambig=%v wrongUse=%v wrongAlg=%v", hasSame, hasAmbig, hasWrongUse, hasWrongAlg)
	}

	// Signer ephemeral secret, verifyMAC rejection, and decodeStrictJSONObject edges.
	ephemeral, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner empty: %v", err)
	}
	hTok := ephemeral.SignHost("AB23CD")
	if role, _, ok := ephemeral.Verify(hTok, "ab23cd"); !ok || role != RoleHost {
		t.Fatalf("ephemeral verify=(%q,%v), want (host,true)", role, ok)
	}
	if ephemeral.verifyMAC("payload", strings.Repeat("A", 64)) {
		t.Fatal("verifyMAC must reject uppercase hex")
	}
	if (*Signer)(nil).verifyMAC("payload", strings.Repeat("a", 64)) {
		t.Fatal("nil Signer verifyMAC must return false")
	}
	var obj map[string]any
	if err := decodeStrictJSONObject([]byte(`{"email":"a@example.test","Email":"b@example.test"}`), []string{"email"}, &obj); err == nil {
		t.Fatal("expected non-canonical casing error")
	}
}

func TestAuthHardenR264ConcurrentOAuthIAPAndSignerRace(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	jwks := r264JWKSBody("kid-race", &priv.PublicKey)
	proxySecret := []byte("r264-concurrent-proxy-secret-key")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/r264",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		ProxySharedSecret: proxySecret,
		JWKURL:            "https://jwks.example.test/race",
	})
	v.httpClient = &http.Client{Transport: r264RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(jwks)),
		}, nil
	})}
	v.now = func() time.Time { return now }

	adminJWT := r264SignES256JWT(t, priv,
		`{"alg":"ES256","kid":"kid-race"}`,
		`{"iss":"https://cloud.google.com/iap","aud":"/projects/1/apps/r264","sub":"s1","email":"admin@example.test","iat":1772452790,"exp":1772452860}`,
	)
	proxySig := SignProxyAssertion(proxySecret, adminJWT, now)
	signer, err := NewSigner("r264-concurrent-signer-secret!!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "r264-cid",
		ClientSecret: "r264-csec",
		AuthURL:      "https://oauth.example.test/auth",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/host", nil)
				if (id+j)%2 == 0 {
					req.Header.Set(IAPAssertionHeader, adminJWT)
				} else {
					req.Header.Set(ProxyIAPAssertionHeader, adminJWT)
					req.Header.Set(ProxyAuthHeader, proxySig)
				}
				if _, err := v.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("VerifyRequest: %v", err)
				}
				tok := signer.SignPlayerWithTTL("AB23CD", "pid-1", 5*time.Minute)
				if role, pid, ok := signer.VerifyAt(tok, "ab23cd", now); !ok || role != RolePlayer || pid != "pid-1" {
					t.Errorf("VerifyAt=(%q,%q,%v)", role, pid, ok)
				}
				rec := httptest.NewRecorder()
				oauth.HandleStart(nil)(rec, req)
				if rec.Code != http.StatusFound {
					t.Errorf("HandleStart status=%d", rec.Code)
				}
			}
		}(i)
	}
	wg.Wait()
}
