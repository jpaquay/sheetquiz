package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuthEdgesR16GoogleOAuthRevokeAndExchange(t *testing.T) {
	keyMat := strings.Repeat("r", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "revoke") {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_token"}`))
			return
		}
		if strings.Contains(r.URL.Path, "token") {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id",
		ClientSecret: "client-secret",
		CookieKey:    signer.KeyMaterial(),
		RevokeURL:    srv.URL + "/revoke",
		TokenURL:     srv.URL + "/token",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// Test revokeTokenBestEffort with error response
	goAuth.revokeTokenBestEffort(context.Background(), "some-token")

	// Test exchangeCode error path
	_, err = goAuth.exchangeCode(context.Background(), "bad-code", "http://localhost/callback", "verifier")
	if err == nil {
		t.Error("expected error for exchangeCode with bad code")
	}
}

func TestAuthEdgesR16IAPVerifierJWKAndVerify(t *testing.T) {
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer jwkSrv.Close()

	iap := NewIAPVerifier(IAPConfig{
		Audience: "/projects/123456/apps/test",
		JWKURL:   jwkSrv.URL,
	})
	if iap == nil {
		t.Fatal("expected non-nil IAPVerifier")
	}

	// VerifyToken with invalid JWT structure
	_, err := iap.VerifyToken(context.Background(), "not.a.valid.jwt", time.Now())
	if err == nil {
		t.Error("expected error verifying malformed JWT")
	}
}
