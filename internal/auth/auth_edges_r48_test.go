package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIAPVerifierNilReceiverSafetyR48(t *testing.T) {
	var v *IAPVerifier
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v.Required() {
				t.Errorf("(*IAPVerifier)(nil).Required() = true, want false")
			}
			if v.IsAllowedEmail("admin@example.com") {
				t.Errorf("(*IAPVerifier)(nil).IsAllowedEmail() = true, want false")
			}
			if v.IsAllowedEmail("") {
				t.Errorf("(*IAPVerifier)(nil).IsAllowedEmail(\"\") = true, want false")
			}
		}()
	}
	wg.Wait()
}

func TestIAPVerifierGetKeyFailureAndCooldownR48(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required: true,
		Audience: "/projects/test/apps/sheetquiz",
		JWKURL:   srv.URL,
	})
	// Route through the in-memory httptest server client (no external network).
	v.httpClient = srv.Client()

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.getKey(context.Background(), "missing-kid")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err == nil {
			t.Fatal("expected error from getKey when JWK endpoint returns 500")
		}
		if errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("expected refresh error, got ErrIAPUnknownKey: %v", err)
		}
	}
	if calls.Load() == 0 {
		t.Fatal("expected at least one JWK fetch attempt")
	}
}
