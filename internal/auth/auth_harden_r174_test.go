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

func TestAuthHardenR174ComprehensiveStressAndEdges(t *testing.T) {
	masterSecret := strings.Repeat("R174MasterSecretKeyMaterial32Bytes!!", 2)
	signer, err := NewSigner(masterSecret)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	ephemeralSigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner(\"\"): %v", err)
	}

	admins := ParseAdminEmails("admin1-r174@example.com, admin2-r174@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/174000/global/backendServices/174",
		AdminEmails: admins,
	})
	if verifier == nil {
		t.Fatalf("NewIAPVerifier returned nil")
	}

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r174",
		ClientSecret: "dummy-client-secret-r174",
		RedirectURL:  "https://quiz.example.com/oauth/callback",
		CookieKey:    []byte("cookie-key-r174-material-32bytes!!"),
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
				room := "ROOM174"
				playerID := "player-r174"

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
				sub := DeriveSubkey(signer.KeyMaterial(), "r174-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("1740987654") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("r174abc")
				if upper != "R174ABC" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("R174XYZ")
				if lower != "r174xyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "10.0.0.174")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// OAuth session read & error sanitization
				_, _ = oauth.ReadSession(req)
				_ = sanitizeOAuthError("oauth error r174")
				_ = safeIAPError(context.DeadlineExceeded)

				// IAP email allowlist check
				if !verifier.IsAllowedEmail("admin1-r174@example.com") {
					t.Errorf("expected admin1-r174@example.com to be allowed")
				}
				if verifier.IsAllowedEmail("unauthorized-r174@example.com") {
					t.Errorf("expected unauthorized email to be disallowed")
				}
			}
		}(i)
	}

	wg.Wait()
}
