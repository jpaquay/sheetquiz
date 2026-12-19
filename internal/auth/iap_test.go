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
