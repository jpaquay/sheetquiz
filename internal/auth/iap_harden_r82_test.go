package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestIAPHardenR82RefreshKeysConcurrencyAndFallback(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubX := base64.RawURLEncoding.EncodeToString(key.PublicKey.X.Bytes())
	pubY := base64.RawURLEncoding.EncodeToString(key.PublicKey.Y.Bytes())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwks := map[string]any{
			"keys": []map[string]any{
				{
					"kid": "kid-r82-valid",
					"kty": "EC",
					"crv": "P-256",
					"use": "sig",
					"alg": "ES256",
					"x":   pubX,
					"y":   pubY,
				},
				{
					"kid": "kid-r82-invalid-kty",
					"kty": "RSA",
					"crv": "P-256",
				},
				{
					"kid": "kid-r82-ambiguous",
					"kty": "EC",
					"crv": "P-256",
					"x":   pubX,
					"y":   base64.RawURLEncoding.EncodeToString(big.NewInt(123).Bytes()),
				},
				{
					"kid": "kid-r82-ambiguous",
					"kty": "EC",
					"crv": "P-256",
					"x":   pubX,
					"y":   base64.RawURLEncoding.EncodeToString(big.NewInt(456).Bytes()),
				},
			},
		}
		_ = json.NewEncoder(w).Encode(jwks)
	}))
	defer srv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud-r82",
		AdminEmails: ParseAdminEmails("admin@example.invalid"),
		JWKURL:      srv.URL,
	})

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				_, _ = v.getKey(context.Background(), "kid-r82-valid")
			}
		}()
	}
	wg.Wait()

	pub, err := v.getKey(context.Background(), "kid-r82-valid")
	if err != nil {
		t.Fatalf("expected valid key to be fetched: %v", err)
	}
	if pub == nil {
		t.Fatal("expected non-nil public key")
	}

	v.cfg.JWKURL = "https://invalid.example.invalid/jwks"
	v.fetchedAt = time.Time{}
	pubFallback, err := v.getKey(context.Background(), "kid-r82-valid")
	if err != nil {
		t.Fatalf("expected fallback to cached key on fetch error: %v", err)
	}
	if pubFallback == nil {
		t.Fatal("expected non-nil fallback public key")
	}
}

func TestIAPHardenR82RefreshKeysEmptyJWKSet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer srv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required: true,
		Audience: "aud-r82",
		JWKURL:   srv.URL,
	})

	_, err := v.getKey(context.Background(), "kid-any")
	if err == nil {
		t.Fatal("expected error when JWK set contains no valid keys")
	}
}
