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

func TestAuthHardenR202ComprehensiveStressAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R202MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	ephemeralSigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\"): %v", err)
	}

	admins := ParseAdminEmails("admin1-r202@example.com, admin2-r202@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/202000/global/backendServices/202",
		AdminEmails: admins,
	})
	if verifier == nil {
		t.Fatalf("NewIAPVerifier returned nil")
	}

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r202",
		ClientSecret: "dummy-client-secret-r202",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r202-material-32bytes!!"),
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
				room := "ROOM202"
				playerID := "player-r202"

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
				sub := DeriveSubkey(signer.KeyMaterial(), "r202-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("2020987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r202abc")
				if upper != "R202ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R202XYZ")
				if lower != "r202xyz" {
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
				_ = verifier.IsAllowedEmail("admin1-r202@example.com")
				_, _ = verifier.VerifyToken(ctx, "dummy.jwt.token", time.Now())
			}
		}(i)
	}
	wg.Wait()
}
