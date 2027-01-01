package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestIAPHardenR56Edges(t *testing.T) {
	emails := ParseAdminEmails(" Admin@R56.LOCAL , ,  ,invalid\r\nemail,admin2@r56.local")
	if len(emails) != 2 {
		t.Fatalf("ParseAdminEmails count = %d, want 2", len(emails))
	}
	if _, ok := emails["admin@r56.local"]; !ok {
		t.Fatal("missing admin@r56.local")
	}

	secret := []byte("dummy-secret-r56")
	now := time.Now().UTC()
	sig := SignProxyAssertion(secret, "dummy-token-r56", now)
	if sig == "" {
		t.Fatal("SignProxyAssertion returned empty")
	}

	if !VerifyProxyAssertion(secret, "dummy-token-r56", sig, now) {
		t.Fatal("VerifyProxyAssertion failed on valid signature")
	}

	if VerifyProxyAssertion(nil, "dummy-token-r56", sig, now) {
		t.Fatal("VerifyProxyAssertion should fail with nil secret")
	}
	if VerifyProxyAssertion(secret, "tampered-token-r56", sig, now) {
		t.Fatal("VerifyProxyAssertion should fail with tampered token")
	}
	if VerifyProxyAssertion(secret, "dummy-token-r56", "invalid.signature", now) {
		t.Fatal("VerifyProxyAssertion should fail with invalid signature format")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer srv.Close()

	cfg := IAPConfig{
		Required:    true,
		Audience:    "client-id-r56",
		AdminEmails: map[string]struct{}{"admin@r56.local": {}},
		JWKURL:      srv.URL,
	}
	verifier := NewIAPVerifier(cfg)
	if !verifier.Required() {
		t.Fatal("Required() should be true")
	}
	if !verifier.IsAllowedEmail("ADMIN@r56.local") {
		t.Fatal("IsAllowedEmail failed")
	}
	if verifier.IsAllowedEmail("other@r56.local") {
		t.Fatal("IsAllowedEmail should be false for unlisted email")
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	_, err := verifier.VerifyRequest(context.Background(), req)
	if err == nil {
		t.Fatal("VerifyRequest should fail missing header")
	}
}

func TestIAPHardenR56ConcurrencyRace(t *testing.T) {
	secret := []byte("dummy-secret-r56")
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				now := time.Now().UTC()
				sig := SignProxyAssertion(secret, "dummy-token-r56", now)
				_ = VerifyProxyAssertion(secret, "dummy-token-r56", sig, now)
				_ = ParseAdminEmails("a@r56.local,b@r56.local")
			}
		}()
	}
	wg.Wait()
}
