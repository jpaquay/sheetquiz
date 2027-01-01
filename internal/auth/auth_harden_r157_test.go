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

func TestAuthHardenR157ComprehensiveConcurrencyAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R157MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	admins := ParseAdminEmails("admin1-r157@example.com, admin2-r157@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/157000/global/backendServices/157",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r157",
		ClientSecret: "dummy-client-secret-r157",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r157-material-32bytes!!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 32
	const iterations = 60

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			for j := 0; j < iterations; j++ {
				room := "ROOM157"
				playerID := "player-r157"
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
				sub := DeriveSubkey(signer.KeyMaterial(), "r157-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("1570987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r157abc")
				if upper != "R157ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R157XYZ")
				if lower != "r157xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "10.0.0.157")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// IAP Assertion & Verifier edges
				proxySecret := []byte("r157-proxy-secret-material")
				now := time.Now()
				assertion := SignProxyAssertion(proxySecret, "dummy-iap-jwt-r157", now)
				if !VerifyProxyAssertion(proxySecret, "dummy-iap-jwt-r157", assertion, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}
				if !verifier.IsAllowedEmail("admin1-r157@example.com") {
					t.Errorf("IsAllowedEmail failed")
				}

				// Google OAuth seal/open JSON edges
				oauthSess := &GoogleOAuthSession{
					Email:       "admin1-r157@example.com",
					AccessToken: "dummy-access-token-r157",
					ExpiresAt:   time.Now().Add(time.Hour).Unix(),
				}
				sealed, err := oauth.sealJSON(oauthSess)
				if err != nil {
					t.Errorf("sealJSON error: %v", err)
				}
				var parsed GoogleOAuthSession
				if err := oauth.openJSON(sealed, &parsed); err != nil {
					t.Errorf("openJSON error: %v", err)
				}
				if parsed.Email != oauthSess.Email {
					t.Errorf("parsed email mismatch")
				}
			}
		}(i)
	}
	wg.Wait()
}
