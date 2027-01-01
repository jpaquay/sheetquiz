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

func TestAuthHardenR210ComprehensiveStressAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R210MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	ephemeralSigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\"): %v", err)
	}

	admins := ParseAdminEmails("admin1-r210@example.com, admin2-r210@example.com, ADMIN3-R210@EXAMPLE.COM")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/210000/global/backendServices/210",
		AdminEmails: admins,
	})
	if verifier == nil {
		t.Fatalf("NewIAPVerifier returned nil")
	}

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r210",
		ClientSecret: "dummy-client-secret-r210",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r210-material-32bytes!!"),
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
				room := "ROOM210"
				playerID := "player-r210"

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
				sub := DeriveSubkey(signer.KeyMaterial(), "r210-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("2100987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r210abc")
				if upper != "R210ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R210XYZ")
				if lower != "r210xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie helpers & request helpers
				rec := httptest.NewRecorder()
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://quiz.example.com/", nil)
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-Forwarded-For", "192.0.2.10")

				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)

				if !IsHTTPS(req) {
					t.Errorf("IsHTTPS failed")
				}

				// IAP & OAuth checks
				if verifier.Required() {
					t.Errorf("expected not required")
				}
				if !verifier.IsAllowedEmail("admin1-r210@example.com") {
					t.Errorf("expected allowed admin email")
				}
				if verifier.IsAllowedEmail("stranger-r210@example.com") {
					t.Errorf("expected stranger email rejected")
				}

				// Sanity checks on oauth helpers
				if hasUnsafeOAuthTokenChar("token-r210") {
					t.Errorf("unexpected unsafe token char")
				}
			}
		}(i)
	}
	wg.Wait()
}
