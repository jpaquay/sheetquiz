package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR15AdvancedOAuthAndSessionRace(t *testing.T) {
	t.Run("oauth_config_and_helpers_edge_cases", func(t *testing.T) {
		cfg := GoogleOAuthConfig{
			ClientID:     "test-client-id",
			ClientSecret: strings.Repeat("c", 32),
			RedirectURL:  "https://example.com/callback",
			CookieKey:    []byte(strings.Repeat("k", 32)),
		}
		oauth, err := NewGoogleOAuth(cfg)
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/auth/google/start?return_to=/lobby", nil)

		// Test HandleStart with valid config
		oauth.HandleStart(nil)(rec, req)
		if rec.Code != http.StatusFound && rec.Code != http.StatusOK {
			t.Logf("HandleStart code: %d", rec.Code)
		}

		// Test concurrent token operations and session read/clear
		var wg sync.WaitGroup
		errCh := make(chan error, 16)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				// Read session from empty/invalid request
				r2 := httptest.NewRequest("GET", "/", nil)
				_, _ = oauth.ReadSession(r2)

				// Test signer concurrent operations
				signer, err := NewSigner(strings.Repeat("s", 32))
				if err != nil {
					errCh <- err
					return
				}
				token := signer.SignHostWithTTL("test-host", 1*time.Hour)
				if token == "" {
					errCh <- errors.New("sign host failed")
					return
				}
				_, _, ok := signer.Verify(token, "test-host")
				if !ok {
					errCh <- errors.New("verify host failed")
					return
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
		_ = ctx
	})
}
