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

func TestAuthHardenR206ComprehensiveStressAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R206MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	ephemeralSigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\"): %v", err)
	}

	admins := ParseAdminEmails("admin1-r206@example.com, admin2-r206@example.com, ADMIN3-R206@EXAMPLE.COM")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/206000/global/backendServices/206",
		AdminEmails: admins,
	})
	if verifier == nil {
		t.Fatalf("NewIAPVerifier returned nil")
	}

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r206",
		ClientSecret: "dummy-client-secret-r206",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r206-material-32bytes!!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	if !oauth.Configured() {
		t.Errorf("expected oauth to be configured")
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
				room := "ROOM206"
				playerID := "player-r206"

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
				sub := DeriveSubkey(signer.KeyMaterial(), "r206-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("2060987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r206abc")
				if upper != "R206ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R206XYZ")
				if lower != "r206xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie helpers & request helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/room", nil)
				req.Header.Set("X-Forwarded-For", "127.0.0.1")
				req.Header.Set("X-Forwarded-Proto", "https")

				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)

				if !IsHTTPS(req) {
					t.Errorf("IsHTTPS failed")
				}
				if !IsTrustedProxyAddr("127.0.0.1:1234") {
					t.Errorf("IsTrustedProxyAddr failed")
				}

				// IAP and OAuth verification edge calls
				if !verifier.IsAllowedEmail("admin1-r206@example.com") {
					t.Errorf("IsAllowedEmail failed for admin1")
				}
				if !verifier.IsAllowedEmail("admin3-r206@example.com") {
					t.Errorf("IsAllowedEmail failed for admin3 (case insensitivity)")
				}
				_, _ = verifier.VerifyToken(ctx, "dummy.jwt.token.r206", time.Now())
			}
		}(i)
	}
	wg.Wait()
}
