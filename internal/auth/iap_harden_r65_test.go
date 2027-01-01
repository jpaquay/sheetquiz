package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type panicOnceRoundTripper struct {
	panicked atomic.Bool
}

func (p *panicOnceRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	if p.panicked.CompareAndSwap(false, true) {
		panic("boom-r65")
	}
	return nil, nil
}

func TestIAPHardenR65NilAndZeroVerifierFailClosed(t *testing.T) {
	var nilV *IAPVerifier
	if nilV.Required() {
		t.Fatal("nil IAPVerifier.Required must be false")
	}
	if nilV.IsAllowedEmail("player.r65.local") {
		t.Fatal("nil IAPVerifier.IsAllowedEmail must be false")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(IAPAssertionHeader, "dummy-token-r65")
	if _, err := nilV.VerifyRequest(context.Background(), req); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nilV.VerifyRequest err = %v, want ErrIAPInvalidToken", err)
	}
	if _, err := nilV.VerifyToken(context.Background(), "dummy-token-r65", time.Now().UTC()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nilV.VerifyToken err = %v, want ErrIAPInvalidToken", err)
	}
	if _, err := nilV.getKey(context.Background(), "kid-r65"); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nilV.getKey err = %v, want ErrIAPInvalidToken", err)
	}
	if err := nilV.refreshKeys(context.Background()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nilV.refreshKeys err = %v, want ErrIAPInvalidToken", err)
	}

	// Zero-value verifier (nil now, nil httpClient) must fail closed without panicking.
	zeroV := &IAPVerifier{cfg: IAPConfig{Required: true, Audience: "aud-r65"}}
	if _, err := zeroV.VerifyRequest(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("zeroV.VerifyRequest missing header err = %v, want ErrIAPMissingHeader", err)
	}
	if err := zeroV.refreshKeys(context.Background()); err == nil {
		t.Fatal("zeroV.refreshKeys with nil httpClient must return error")
	}
}

func TestIAPHardenR65RefreshKeysPanicAndNilResponseDoNotDeadlock(t *testing.T) {
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud-r65",
		AdminEmails: ParseAdminEmails("admin@player.r65.local"),
		JWKURL:      "https://example.invalid/jwk",
	})
	v.httpClient = &http.Client{Transport: &panicOnceRoundTripper{}}

	// First call panics inside RoundTrip; defer must clear inFlight and return an error.
	if err := v.refreshKeys(context.Background()); err == nil {
		t.Fatal("expected error from panicking JWK transport")
	}

	// Second call must NOT deadlock and must fail closed on nil *http.Response.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := v.refreshKeys(ctx); err == nil {
		t.Fatal("expected error from nil HTTP response")
	}
}

func TestIAPHardenR65ProxyAssertionRejectsUnsafeRunesAndRaces(t *testing.T) {
	secret := []byte("dummy-token-r65-secret")
	now := time.Now().UTC()
	sig := SignProxyAssertion(secret, "dummy-token-r65", now)
	if sig == "" {
		t.Fatal("SignProxyAssertion returned empty")
	}
	if !VerifyProxyAssertion(secret, "dummy-token-r65", sig, now) {
		t.Fatal("VerifyProxyAssertion failed on valid assertion")
	}
	if VerifyProxyAssertion(secret, "dummy-token-r65\x00", sig, now) {
		t.Fatal("VerifyProxyAssertion must reject NUL control byte")
	}
	if VerifyProxyAssertion(secret, "dummy-token-r65\x7f", sig, now) {
		t.Fatal("VerifyProxyAssertion must reject DEL control byte")
	}
	if isLowerHex("ABCD") || !isLowerHex("0123456789abcdef") {
		t.Fatal("isLowerHex mismatch")
	}

	// Concurrent refreshKeys + VerifyRequest race check.
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r65",
		AdminEmails:       ParseAdminEmails("admin@player.r65.local"),
		JWKURL:            "https://example.invalid/jwk",
		ProxySharedSecret: secret,
	})
	v.httpClient = &http.Client{Transport: &panicOnceRoundTripper{}}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				_ = v.refreshKeys(context.Background())
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(ProxyIAPAssertionHeader, "dummy-token-r65")
				req.Header.Set(ProxyAuthHeader, sig)
				_, _ = v.VerifyRequest(context.Background(), req)
			}
		}()
	}
	wg.Wait()
}
