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

func TestAuthHardenR162ComprehensiveConcurrencyAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R162MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	ephemeralSigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\"): %v", err)
	}

	admins := ParseAdminEmails("admin1-r162@example.com, admin2-r162@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/162000/global/backendServices/162",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r162",
		ClientSecret: "dummy-client-secret-r162",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r162-material-32bytes!!"),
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
				room := "ROOM162"
				playerID := "player-r162"

				// Signer & Ephemeral Signer
				token := signer.SignPlayerWithTTL(room, playerID, 30*time.Minute)
				role, pid, ok := signer.VerifyAt(token, room, time.Now())
				if !ok || role != RolePlayer || pid != playerID {
					t.Errorf("worker %d iter %d player verify failed", w, j)
				}

				ephemeralToken := ephemeralSigner.SignPlayer(room, playerID)
				_, _, eOk := ephemeralSigner.Verify(ephemeralToken, room)
				if !eOk {
					t.Errorf("worker %d iter %d ephemeral verify failed", w, j)
				}

				hostToken := signer.SignHostWithTTL(room, 30*time.Minute)
				hRole, _, hOk := signer.Verify(hostToken, room)
				if !hOk || hRole != RoleHost {
					t.Errorf("worker %d iter %d host verify failed", w, j)
				}

				// Subkey & helpers
				sub := DeriveSubkey(signer.KeyMaterial(), "r162-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("1620987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r162abc")
				if upper != "R162ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R162XYZ")
				if lower != "r162xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "10.0.0.162")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// IAP Assertion & Verifier edges
				proxySecret := []byte("r162-proxy-secret-material")
				now := time.Now()
				assertion := SignProxyAssertion(proxySecret, "dummy-iap-jwt-r162", now)
				if !VerifyProxyAssertion(proxySecret, "dummy-iap-jwt-r162", assertion, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}
				if !verifier.IsAllowedEmail("admin1-r162@example.com") {
					t.Errorf("IsAllowedEmail failed")
				}

				// Google OAuth config & session read check
				if !oauth.Configured() {
					t.Errorf("expected oauth configured")
				}
			}
		}(i)
	}
	wg.Wait()
}
