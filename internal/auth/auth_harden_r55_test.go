package auth

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthSessionAndGoogleOAuthHardenR55Edges(t *testing.T) {
	t.Run("session_subkey_and_signer_edges", func(t *testing.T) {
		subKey := DeriveSubkey([]byte("r55-master"), "r55-info")
		if len(subKey) == 0 {
			t.Error("DeriveSubkey returned empty key")
		}

		signer, err := NewSigner("r55-signer-key")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}

		// Test sign methods with valid/expired TTLs
		hostSig := signer.SignHost("R55ROOM")
		if hostSig == "" {
			t.Error("SignHost returned empty signature")
		}
		hostTTL := signer.SignHostWithTTL("R55ROOM", time.Hour)
		if hostTTL == "" {
			t.Error("SignHostWithTTL returned empty signature")
		}

		playerSig := signer.SignPlayer("R55ROOM", "player-r55")
		if playerSig == "" {
			t.Error("SignPlayer returned empty signature")
		}
		playerTTL := signer.SignPlayerWithTTL("R55ROOM", "player-r55", time.Hour)
		if playerTTL == "" {
			t.Error("SignPlayerWithTTL returned empty signature")
		}
	})

	t.Run("google_oauth_nil_and_unconfigured_edges", func(t *testing.T) {
		var nilOAuth *GoogleOAuth
		if nilOAuth.Configured() {
			t.Error("nilOAuth.Configured() should be false")
		}

		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start?return_to=/host", nil)
		rec := httptest.NewRecorder()
		nilOAuth.HandleStart(nil)(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("nilOAuth.HandleStart code = %d, want 503", rec.Code)
		}

		rec2 := httptest.NewRecorder()
		nilOAuth.ClearSession(rec2, req)

		if _, ok := nilOAuth.ReadSession(req); ok {
			t.Error("nilOAuth.ReadSession should return false")
		}

		unconfOAuth, err := NewGoogleOAuth(GoogleOAuthConfig{})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		if unconfOAuth.Configured() {
			t.Error("unconfOAuth.Configured() should be false when ClientID is empty")
		}

		rec3 := httptest.NewRecorder()
		unconfOAuth.HandleStart(nil)(rec3, req)
		if rec3.Code != http.StatusServiceUnavailable {
			t.Errorf("unconfOAuth.HandleStart code = %d, want 503", rec3.Code)
		}
	})

	t.Run("google_oauth_concurrent_race", func(t *testing.T) {
		oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "dummy-client-id-r55",
			ClientSecret: "dummy-secret-r55",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					_ = oauth.Configured()
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					_, _ = oauth.ReadSession(req)
				}
			}()
		}
		wg.Wait()
	})
}
