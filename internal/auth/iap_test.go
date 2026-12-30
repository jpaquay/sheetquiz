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
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func signTestIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]string{
		"alg": "ES256",
		"typ": "JWT",
		"kid": kid,
	})
	payBytes, _ := json.Marshal(claims)

	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestIAPVerifier(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{
					"kid": "test-kid-1",
					"kty": "EC",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(xBytes),
					"y":   base64.RawURLEncoding.EncodeToString(yBytes),
				},
			},
		})
	}))
	defer jwkSrv.Close()

	if DefaultHostAdminEmails != "" {
		t.Fatalf("expected DefaultHostAdminEmails to be empty by default, got %q", DefaultHostAdminEmails)
	}

	adminEmails := ParseAdminEmails("host1@example.com,host2@example.com,admin@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/123456789012/global/backendServices/12345",
		AdminEmails: adminEmails,
		JWKURL:      jwkSrv.URL,
	})

	now := time.Now().UTC()
	for _, allowed := range []string{"Host1@example.com", "host2@example.com", "admin@example.com"} {
		validJWT := signTestIAPJWT(t, priv, "test-kid-1", map[string]any{
			"iss":   "https://cloud.google.com/iap",
			"aud":   "/projects/123456789012/global/backendServices/12345",
			"sub":   "accounts.google.com:111",
			"email": allowed,
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 300,
		})

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		req.Header.Set(IAPAssertionHeader, validJWT)

		ident, err := verifier.VerifyRequest(context.Background(), req)
		if err != nil {
			t.Fatalf("VerifyRequest(%s) failed: %v", allowed, err)
		}
		if !ident.IsAdmin {
			t.Fatalf("expected IsAdmin=true for %s", allowed)
		}
	}

	// Empty allowlist must fail closed.
	emptyVerifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/123456789012/global/backendServices/12345",
		AdminEmails: nil,
		JWKURL:      jwkSrv.URL,
	})
	allowedJWT := signTestIAPJWT(t, priv, "test-kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/123456789012/global/backendServices/12345",
		"sub":   "accounts.google.com:111",
		"email": "admin@example.com",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})
	if _, err := emptyVerifier.VerifyToken(context.Background(), allowedJWT, now); !errors.Is(err, ErrIAPUnauthorized) {
		t.Fatalf("empty allowlist must fail closed with ErrIAPUnauthorized, got %v", err)
	}

	// Non-allowlisted user must be rejected with ErrIAPUnauthorized.
	nonAdminJWT := signTestIAPJWT(t, priv, "test-kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/123456789012/global/backendServices/12345",
		"sub":   "accounts.google.com:222",
		"email": "intruder@example.com",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), nonAdminJWT, now); !errors.Is(err, ErrIAPUnauthorized) {
		t.Fatalf("expected ErrIAPUnauthorized, got %v", err)
	}

	// Wrong audience must fail.
	wrongAudJWT := signTestIAPJWT(t, priv, "test-kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/999/apps/wrong",
		"sub":   "accounts.google.com:111",
		"email": "admin@example.com",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), wrongAudJWT, now); !errors.Is(err, ErrIAPInvalidAudience) {
		t.Fatalf("expected ErrIAPInvalidAudience, got %v", err)
	}

	// Comma-separated audiences allow either LB backend or direct Cloud Run IAP audience.
	multiVerifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "123456789012-client.apps.googleusercontent.com, /projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		AdminEmails: adminEmails,
		JWKURL:      jwkSrv.URL,
	})
	for _, aud := range []string{
		"123456789012-client.apps.googleusercontent.com",
		"/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
	} {
		tok := signTestIAPJWT(t, priv, "test-kid-1", map[string]any{
			"iss":   "https://cloud.google.com/iap",
			"aud":   aud,
			"sub":   "accounts.google.com:111",
			"email": "host2@example.com",
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 300,
		})
		if _, err := multiVerifier.VerifyToken(context.Background(), tok, now); err != nil {
			t.Fatalf("expected audience %q to succeed, got %v", aud, err)
		}
	}
}

func TestProxyAssertionAndVerifyRequest(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "proxy-k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	secret := []byte("0123456789abcdef0123456789abcdef")
	now := time.Now().UTC()
	validJWT := signTestIAPJWT(t, priv, "proxy-k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		"sub":   "accounts.google.com:999",
		"email": "admin@example.com",
		"iat":   now.Unix() - 5,
		"exp":   now.Unix() + 300,
	})

	sig := SignProxyAssertion(secret, validJWT, now)
	if sig == "" {
		t.Fatal("SignProxyAssertion returned empty string")
	}
	if !VerifyProxyAssertion(secret, validJWT, sig, now) {
		t.Fatal("VerifyProxyAssertion rejected valid signature")
	}
	if !VerifyProxyAssertion(secret, validJWT, sig, now.Add(59*time.Second)) {
		t.Fatal("VerifyProxyAssertion should allow +59s skew")
	}
	if VerifyProxyAssertion(secret, validJWT, sig, now.Add(61*time.Second)) {
		t.Fatal("VerifyProxyAssertion must reject >60s past skew")
	}
	if VerifyProxyAssertion(secret, validJWT, sig, now.Add(-61*time.Second)) {
		t.Fatal("VerifyProxyAssertion must reject >60s future skew")
	}
	if VerifyProxyAssertion([]byte("wrong-secret"), validJWT, sig, now) {
		t.Fatal("VerifyProxyAssertion must reject wrong secret")
	}
	if VerifyProxyAssertion(secret, validJWT+".tamper", sig, now) {
		t.Fatal("VerifyProxyAssertion must reject modified JWT")
	}
	if VerifyProxyAssertion(secret, validJWT, "not-a-valid-sig", now) {
		t.Fatal("VerifyProxyAssertion must reject malformed signature")
	}

	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})

	// Valid proxy headers (X-Goog-IAP-JWT-Assertion stripped by GFE) must succeed.
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set(ProxyIAPAssertionHeader, validJWT)
	req.Header.Set(ProxyAuthHeader, sig)
	ident, err := verifier.VerifyRequest(context.Background(), req)
	if err != nil {
		t.Fatalf("VerifyRequest with proxy headers failed: %v", err)
	}
	if !ident.IsAdmin || ident.Email != "admin@example.com" {
		t.Fatalf("unexpected ident: %+v", ident)
	}

	// Spoofed X-SheetQuiz-Proxy-Auth must fail with ErrIAPInvalidProxyAuth.
	badReq := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	badReq.Header.Set(ProxyIAPAssertionHeader, validJWT)
	badReq.Header.Set(ProxyAuthHeader, "12345.deadbeef")
	if _, err := verifier.VerifyRequest(context.Background(), badReq); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("expected ErrIAPInvalidProxyAuth, got %v", err)
	}

	// Missing X-SheetQuiz-Proxy-Auth must fail with ErrIAPMissingHeader.
	missingAuthReq := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	missingAuthReq.Header.Set(ProxyIAPAssertionHeader, validJWT)
	if _, err := verifier.VerifyRequest(context.Background(), missingAuthReq); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader, got %v", err)
	}

	// Valid HMAC wrapping a non-admin email must still fail with ErrIAPUnauthorized.
	nonAdminJWT := signTestIAPJWT(t, priv, "proxy-k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		"sub":   "accounts.google.com:888",
		"email": "stranger@example.com",
		"iat":   now.Unix() - 5,
		"exp":   now.Unix() + 300,
	})
	nonAdminReq := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	nonAdminReq.Header.Set(ProxyIAPAssertionHeader, nonAdminJWT)
	nonAdminReq.Header.Set(ProxyAuthHeader, SignProxyAssertion(secret, nonAdminJWT, now))
	if _, err := verifier.VerifyRequest(context.Background(), nonAdminReq); !errors.Is(err, ErrIAPUnauthorized) {
		t.Fatalf("expected ErrIAPUnauthorized for non-admin proxy JWT, got %v", err)
	}
}

func TestIAPVerifierEmptyAudienceFailsClosed(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{
					"kid": "k-empty",
					"kty": "EC",
					"crv": "P-256",
					"x":   base64.RawURLEncoding.EncodeToString(xBytes),
					"y":   base64.RawURLEncoding.EncodeToString(yBytes),
				},
			},
		})
	}))
	defer jwkSrv.Close()

	now := time.Now().UTC()
	jwtToken := signTestIAPJWT(t, priv, "k-empty", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/999999999999/global/backendServices/other-project",
		"sub":   "accounts.google.com:555",
		"email": "admin@example.com",
		"iat":   now.Unix() - 5,
		"exp":   now.Unix() + 300,
	})

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	if _, err := verifier.VerifyToken(context.Background(), jwtToken, now); !errors.Is(err, ErrIAPInvalidAudience) {
		t.Fatalf("expected ErrIAPInvalidAudience when IAP_AUDIENCE is empty, got %v", err)
	}
}

func TestIAPVerifierJWKCooldownAndSingleflight(t *testing.T) {
	priv1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 1: %v", err)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 2: %v", err)
	}
	encodeKey := func(kid string, pub *ecdsa.PublicKey) map[string]string {
		xBytes, yBytes := make([]byte, 32), make([]byte, 32)
		pub.X.FillBytes(xBytes)
		pub.Y.FillBytes(yBytes)
		return map[string]string{
			"kid": kid,
			"kty": "EC",
			"crv": "P-256",
			"x":   base64.RawURLEncoding.EncodeToString(xBytes),
			"y":   base64.RawURLEncoding.EncodeToString(yBytes),
		}
	}

	var fetchCount atomic.Int32
	var includeKey2 atomic.Bool
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		time.Sleep(40 * time.Millisecond) // allow concurrent callers to coalesce
		keys := []map[string]string{encodeKey("kid-1", &priv1.PublicKey)}
		if includeKey2.Load() {
			keys = append(keys, encodeKey("kid-2", &priv2.PublicKey))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	defer jwkSrv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = getNow

	unknownJWT := signTestIAPJWT(t, priv2, "kid-2", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   getNow().Unix() - 5,
		"exp":   getNow().Unix() + 600,
	})

	// 1. 20 concurrent unknown-kid requests must coalesce into a single JWK fetch.
	var wg sync.WaitGroup
	errs := make([]error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = verifier.VerifyToken(context.Background(), unknownJWT, getNow())
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if !errors.Is(e, ErrIAPUnknownKey) {
			t.Fatalf("caller %d err = %v, want ErrIAPUnknownKey", i, e)
		}
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("concurrent unknown-kid JWK fetch count = %d, want 1 (singleflight)", got)
	}

	// 2. Subsequent unknown-kid requests within 60s cooldown must NOT trigger another fetch.
	advance(30 * time.Second)
	for i := 0; i < 5; i++ {
		if _, err := verifier.VerifyToken(context.Background(), unknownJWT, getNow()); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("cooldown call %d err = %v, want ErrIAPUnknownKey", i, err)
		}
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("JWK fetch count during 60s cooldown = %d, want 1", got)
	}

	// 3. After 60s cooldown elapses, a rotated key (kid-2) is fetched and accepted.
	includeKey2.Store(true)
	advance(31 * time.Second)
	ident, err := verifier.VerifyToken(context.Background(), unknownJWT, getNow())
	if err != nil {
		t.Fatalf("expected rotated key kid-2 to succeed after cooldown, got %v", err)
	}
	if !ident.IsAdmin || ident.Email != "admin@example.com" {
		t.Fatalf("unexpected ident after rotation: %+v", ident)
	}
	if got := fetchCount.Load(); got != 2 {
		t.Fatalf("JWK fetch count after cooldown = %d, want 2", got)
	}
}

func TestIAPVerifierNbfMissingIatAndEmptyJWKPreservation(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	var returnEmptyKeys atomic.Bool
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if returnEmptyKeys.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	cur := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = func() time.Time { return cur }

	// 1. Future nbf (> +30s) must be rejected.
	futureNbf := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   cur.Unix() - 5,
		"nbf":   cur.Unix() + 60,
		"exp":   cur.Unix() + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), futureNbf, cur); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected future nbf to fail with ErrIAPInvalidToken, got %v", err)
	}

	// 2. Missing iat (0) must be rejected.
	missingIat := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"exp":   cur.Unix() + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), missingIat, cur); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected missing iat to fail with ErrIAPInvalidToken, got %v", err)
	}

	// 3. Valid token succeeds and populates cache, then an empty JWK refresh preserves cached keys.
	validJWT := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   cur.Unix() - 5,
		"nbf":   cur.Unix() - 5,
		"exp":   cur.Unix() + 7200,
	})
	req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set(IAPAssertionHeader, validJWT)
	if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
		t.Fatalf("valid token VerifyRequest failed: %v", err)
	}

	returnEmptyKeys.Store(true)
	cur = cur.Add(2 * time.Hour)
	if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
		t.Fatalf("expected empty JWK refresh to fall back to preserved cached key, got %v", err)
	}

	// 4. Inverted exp <= iat and negative nbf fail closed.
	inverted := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   cur.Unix(),
		"exp":   cur.Unix(),
	})
	if _, err := verifier.VerifyToken(context.Background(), inverted, cur); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected exp <= iat to fail with ErrIAPInvalidToken, got %v", err)
	}
	negNbf := signTestIAPJWT(t, priv, "k1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   cur.Unix() - 5,
		"nbf":   -10,
		"exp":   cur.Unix() + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), negNbf, cur); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected negative nbf to fail with ErrIAPInvalidToken, got %v", err)
	}

	// 5. Oversized JWT, nil request, and non-positive proxy assertion timestamp fail closed.
	if _, err := verifier.VerifyToken(context.Background(), string(make([]byte, maxIAPTokenLen+1)), cur); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected oversized token to fail with ErrIAPInvalidToken, got %v", err)
	}
	if _, err := verifier.VerifyRequest(context.Background(), nil); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected nil request to fail with ErrIAPMissingHeader, got %v", err)
	}
	zeroSecret := []byte("0123456789abcdef0123456789abcdef")
	zeroSig := SignProxyAssertion(zeroSecret, validJWT, time.Unix(0, 0).UTC())
	if VerifyProxyAssertion(zeroSecret, validJWT, zeroSig, time.Unix(10, 0).UTC()) {
		t.Fatal("expected ts <= 0 proxy assertion to be rejected")
	}

	// 6. JWK fetch must not follow HTTP redirects.
	var jwkRedirected atomic.Bool
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		jwkRedirected.Store(true)
	}))
	defer redirSrv.Close()
	redirVerifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      redirSrv.URL + "/start",
	})
	if _, err := redirVerifier.VerifyToken(context.Background(), validJWT, cur); err == nil {
		t.Fatal("expected JWK redirect to fail")
	}
	if jwkRedirected.Load() {
		t.Fatal("IAP JWK client must not follow redirects")
	}
}

func encodeTestJWK(kid string, pub *ecdsa.PublicKey) map[string]string {
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)
	return map[string]string{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(xBytes),
		"y":   base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

func TestIAPVerifierColdStartFailureCooldown(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	var fetchCount atomic.Int32
	var failUpstream atomic.Bool
	failUpstream.Store(true)
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		if failUpstream.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{encodeTestJWK("kid-1", &priv.PublicKey)},
		})
	}))
	defer jwkSrv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = getNow

	tok := signTestIAPJWT(t, priv, "kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   getNow().Unix() - 5,
		"exp":   getNow().Unix() + 600,
	})

	// Early cancelled context must not fetch or start refresh cooldown.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := verifier.VerifyToken(canceledCtx, tok, getNow()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}
	if got := fetchCount.Load(); got != 0 {
		t.Fatalf("canceled ctx fetch count = %d, want 0", got)
	}

	// First cold-start attempt fetches and fails.
	_, firstErr := verifier.VerifyToken(context.Background(), tok, getNow())
	if firstErr == nil || errors.Is(firstErr, ErrIAPUnknownKey) || !strings.Contains(firstErr.Error(), "status 500") {
		t.Fatalf("first cold-start err = %v, want HTTP 500 refresh error", firstErr)
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("first cold-start fetch count = %d, want 1", got)
	}

	// Repeated calls during cooldown skip refetching and return the cached refresh error.
	for _, step := range []time.Duration{0, 30 * time.Second, 29 * time.Second} {
		advance(step)
		_, err := verifier.VerifyToken(context.Background(), tok, getNow())
		if err == nil || errors.Is(err, ErrIAPUnknownKey) || err.Error() != firstErr.Error() {
			t.Fatalf("cooldown call (t+%s) err = %v, want %v", step, err, firstErr)
		}
		if got := fetchCount.Load(); got != 1 {
			t.Fatalf("fetch count during cold-start cooldown = %d, want 1", got)
		}
	}

	// After cooldown elapses and upstream recovers, retry succeeds.
	failUpstream.Store(false)
	advance(1 * time.Second)
	ident, err := verifier.VerifyToken(context.Background(), tok, getNow())
	if err != nil {
		t.Fatalf("retry after cooldown failed: %v", err)
	}
	if !ident.IsAdmin || ident.Email != "admin@example.com" {
		t.Fatalf("unexpected ident after recovery: %+v", ident)
	}
	if got := fetchCount.Load(); got != 2 {
		t.Fatalf("fetch count after recovery = %d, want 2", got)
	}
}

func TestIAPVerifierWarmCacheFailureCooldown(t *testing.T) {
	priv1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 1: %v", err)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 2: %v", err)
	}

	var fetchCount atomic.Int32
	var failUpstream atomic.Bool
	var includeKey2 atomic.Bool
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		if failUpstream.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		keys := []map[string]string{encodeTestJWK("kid-1", &priv1.PublicKey)}
		if includeKey2.Load() {
			keys = append(keys, encodeTestJWK("kid-2", &priv2.PublicKey))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	defer jwkSrv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = getNow

	tok1 := signTestIAPJWT(t, priv1, "kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   getNow().Unix() - 5,
		"exp":   getNow().Unix() + 14400,
	})
	tok2 := signTestIAPJWT(t, priv2, "kid-2", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   getNow().Unix() - 5,
		"exp":   getNow().Unix() + 14400,
	})

	// Warm the cache with kid-1.
	if _, err := verifier.VerifyToken(context.Background(), tok1, getNow()); err != nil {
		t.Fatalf("initial warm VerifyToken failed: %v", err)
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("initial fetch count = %d, want 1", got)
	}

	// Expire cache TTL with upstream failing: 1 failed refresh happens, cached kid-1 still verifies.
	failUpstream.Store(true)
	advance(jwkCacheTTL + time.Minute)
	if _, err := verifier.VerifyToken(context.Background(), tok1, getNow()); err != nil {
		t.Fatalf("expected cached kid-1 to keep verifying on refresh failure, got %v", err)
	}
	if got := fetchCount.Load(); got != 2 {
		t.Fatalf("fetch count after expired TTL failing refresh = %d, want 2", got)
	}

	// During cooldown, neither expired kid-1 nor unknown kid-2 triggers another fetch.
	advance(30 * time.Second)
	if _, err := verifier.VerifyToken(context.Background(), tok1, getNow()); err != nil {
		t.Fatalf("expected cached kid-1 to verify during failure cooldown, got %v", err)
	}
	if _, err := verifier.VerifyToken(context.Background(), tok2, getNow()); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("unknown kid-2 during warm-cache failure cooldown err = %v, want ErrIAPUnknownKey", err)
	}
	if got := fetchCount.Load(); got != 2 {
		t.Fatalf("fetch count during warm-cache failure cooldown = %d, want 2", got)
	}

	// After cooldown elapses and upstream rotates in kid-2, fetch succeeds and kid-2 is accepted.
	failUpstream.Store(false)
	includeKey2.Store(true)
	advance(31 * time.Second)
	ident, err := verifier.VerifyToken(context.Background(), tok2, getNow())
	if err != nil {
		t.Fatalf("expected rotated kid-2 to succeed after cooldown, got %v", err)
	}
	if !ident.IsAdmin || ident.Email != "admin@example.com" {
		t.Fatalf("unexpected ident after rotation: %+v", ident)
	}
	if got := fetchCount.Load(); got != 3 {
		t.Fatalf("fetch count after rotation recovery = %d, want 3", got)
	}
}

func TestIAPVerifierConcurrentFailingRefreshSingleflight(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	var fetchCount atomic.Int32
	var startedOnce sync.Once
	started := make(chan struct{})
	release := make(chan struct{})
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		startedOnce.Do(func() { close(started) })
		<-release
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	defer jwkSrv.Close()

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/sq",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = func() time.Time { return now }

	tok := signTestIAPJWT(t, priv, "kid-1", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   now.Unix() - 5,
		"exp":   now.Unix() + 600,
	})

	const callers = 20
	var wg sync.WaitGroup
	errs := make([]error, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = verifier.VerifyToken(context.Background(), tok, now)
		}(i)
	}

	<-started
	for i := 0; i < 64; i++ {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()

	for i, e := range errs {
		if e == nil || errors.Is(e, ErrIAPUnknownKey) || !strings.Contains(e.Error(), "status 500") {
			t.Fatalf("caller %d err = %v, want HTTP 500 refresh error", i, e)
		}
	}
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("concurrent failing refresh fetch count = %d, want 1", got)
	}
}
