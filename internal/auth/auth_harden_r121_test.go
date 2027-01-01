package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR121ComprehensiveRegressionAndRace(t *testing.T) {
	signer, err := NewSigner("r121-master-secret-key-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	admins := ParseAdminEmails("admin1@example.com, admin2@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/121000/global/backendServices/121",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r121",
		ClientSecret: "dummy-client-secret-r121",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 16
	const iterations = 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				// 1. Signer & Token edges
				room := "ROOM121"
				playerID := "player-r121"
				token := signer.SignPlayerWithTTL(room, playerID, 30*time.Minute)
				role, pid, ok := signer.VerifyAt(token, room, time.Now())
				if !ok || role != RolePlayer || pid != playerID {
					t.Errorf("worker %d iter %d player verify failed", w, j)
				}

				hostToken := signer.SignHostWithTTL(room, 30*time.Minute)
				hRole, _, hOk := signer.Verify(hostToken, room)
				if !hOk || hRole != RoleHost {
					t.Errorf("worker %d iter %d host verify failed", w, j)
				}

				// Subkey & helpers
				sub := DeriveSubkey(signer.KeyMaterial(), "r121-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("9876543210") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r121abc")
				if upper != "R121ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R121XYZ")
				if lower != "r121xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "10.0.0.121")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// 2. IAP Assertion & Verifier edges
				proxySecret := []byte("r121-proxy-secret-material")
				now := time.Now()
				assertion := SignProxyAssertion(proxySecret, "dummy-iap-jwt-r121", now)
				if !VerifyProxyAssertion(proxySecret, "dummy-iap-jwt-r121", assertion, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}
				if !verifier.IsAllowedEmail("admin1@example.com") {
					t.Errorf("IsAllowedEmail failed")
				}

				reqIAP, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/test", nil)
				reqIAP.Header.Set("X-Goog-IAP-JWT-Assertion", "invalid.jwt.r121")
				_, _ = verifier.VerifyRequest(ctx, reqIAP)

				// 3. OAuth session handling
				recOAuth := httptest.NewRecorder()
				reqOAuth := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/auth/start", nil)
				oauth.ClearSession(recOAuth, reqOAuth)
				_ = oauth.Configured()
			}
		}(i)
	}
	wg.Wait()
}
