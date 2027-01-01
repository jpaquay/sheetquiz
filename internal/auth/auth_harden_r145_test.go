package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR145CompleteRaceAndEdgeCoverage(t *testing.T) {
	masterSecret := strings.Repeat("R145MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	admins := ParseAdminEmails("admin1@example.com, admin2@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/145000/global/backendServices/145",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r145",
		ClientSecret: "dummy-client-secret-r145",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r145-material-32bytes!!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 20
	const iterations = 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				room := "ROOM145"
				playerID := "player-r145"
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
				sub := DeriveSubkey(signer.KeyMaterial(), "r145-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("1450987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r145abc")
				if upper != "R145ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R145XYZ")
				if lower != "r145xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "10.0.0.145")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// IAP Assertion & Verifier edges
				proxySecret := []byte("r145-proxy-secret-material")
				now := time.Now()
				assertion := SignProxyAssertion(proxySecret, "dummy-iap-jwt-r145", now)
				if !VerifyProxyAssertion(proxySecret, "dummy-iap-jwt-r145", assertion, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}
				if !verifier.IsAllowedEmail("admin1@example.com") {
					t.Errorf("IsAllowedEmail failed")
				}

				reqIAP, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/test", nil)
				reqIAP.Header.Set("X-Goog-IAP-JWT-Assertion", "invalid.jwt.r145")
				_, _ = verifier.VerifyRequest(ctx, reqIAP)

				// Google OAuth edges & sanitization
				sanitized := sanitizeOAuthError("access_denied")
				if sanitized != "access_denied" {
					t.Errorf("sanitizeOAuthError failed: %s", sanitized)
				}
				redirReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
				redirReq.Header.Set("X-Forwarded-Host", "quiz.example.com")
				redirReq.Header.Set("X-Forwarded-Proto", "https")
				_ = oauth.redirectURL(redirReq)
			}
		}(i)
	}
	wg.Wait()
}
