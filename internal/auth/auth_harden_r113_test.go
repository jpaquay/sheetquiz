package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR113ComprehensiveEdgesAndRace(t *testing.T) {
	signer, err := NewSigner("r113-auth-master-secret-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	admins := ParseAdminEmails("admin1@example.com, admin2@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/123456/global/backendServices/789",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r113",
		ClientSecret: "dummy-client-secret-r113",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 16
	const iterations = 40

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				// 1. Signer operations & subkey derivation
				roomCode := "ROOM113"
				playerID := "player-r113"
				token := signer.SignPlayerWithTTL(roomCode, playerID, 15*time.Minute)
				role, _, ok := signer.Verify(token, roomCode)
				if !ok || role != RolePlayer {
					t.Errorf("worker %d iter %d player token verify failed (ok=%v, role=%v)", w, j, ok, role)
				}

				hostToken := signer.SignHost(roomCode)
				hostRole, _, hostOk := signer.Verify(hostToken, roomCode)
				if !hostOk || hostRole != RoleHost {
					t.Errorf("worker %d iter %d host token verify failed (ok=%v, role=%v)", w, j, hostOk, hostRole)
				}

				masterKey := signer.KeyMaterial()
				sub := DeriveSubkey(masterKey, "r113-label")
				if len(sub) != 32 {
					t.Errorf("worker %d iter %d invalid subkey length: %d", w, j, len(sub))
				}

				// 2. IAP verifier & request verification checks
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/admin", nil)
				req.Header.Set("X-Goog-IAP-JWT-Assertion", "invalid.jwt.for.r113")
				_, _ = verifier.VerifyRequest(ctx, req)

				// 3. OAuth session clearing & state handling
				rec := httptest.NewRecorder()
				dummyReq := httptest.NewRequest(http.MethodGet, "/auth/google/start", nil)
				oauth.ClearSession(rec, dummyReq)

				_, oauthConfigured := oauth.ReadSession(dummyReq)
				_ = oauthConfigured
			}
		}(i)
	}
	wg.Wait()
}
