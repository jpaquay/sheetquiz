package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR109GoogleOAuthAndIAPRaces(t *testing.T) {
	signer, err := NewSigner("r109-master-secret-key-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	verifier := NewIAPVerifier(IAPConfig{
		Required: false,
		Audience: "test-aud-r109",
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "test-client-id-r109",
		ClientSecret: "test-client-secret-r109",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 12
	const iterations = 30

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				// 1. Session signing & verification under concurrency
				tok := signer.SignPlayerWithTTL("ROOM109", "player-r109", 10*time.Minute)
				_, _, ok := signer.Verify(tok, "ROOM109")
				if !ok {
					t.Errorf("worker %d iter %d verify failed", w, j)
				}

				// 2. IAP request verification checks
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/healthz", nil)
				req.Header.Set("X-Goog-IAP-JWT-Assertion", "invalid.jwt.token")
				_, _ = verifier.VerifyRequest(ctx, req)

				// 3. OAuth ReadSession / ClearSession checks
				rec := httptest.NewRecorder()
				dummyReq := httptest.NewRequest(http.MethodGet, "/auth/start", nil)
				oauth.ClearSession(rec, dummyReq)
			}
		}(i)
	}
	wg.Wait()
}
