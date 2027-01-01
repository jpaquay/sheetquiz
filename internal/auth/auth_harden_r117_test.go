package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR117ComprehensiveStressAndEdges(t *testing.T) {
	signer, err := NewSigner("r117-master-secret-key-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	admins := ParseAdminEmails("admin1@example.com, admin2@example.com")
	verifier := NewIAPVerifier(IAPConfig{
		Required:    false,
		Audience:    "/projects/117000/global/backendServices/117",
		AdminEmails: admins,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r117",
		ClientSecret: "dummy-client-secret-r117",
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
				room := "ROOM117"
				playerID := "player-r117"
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
				sub := DeriveSubkey(signer.KeyMaterial(), "r117-sub")
				if len(sub) != 32 {
					t.Errorf("invalid subkey len: %d", len(sub))
				}
				if !isASCIIDigits("1234567890") {
					t.Errorf("isASCIIDigits failed")
				}
				upper := asciiToUpper("abcXYZ")
				if upper != "ABCXYZ" {
					t.Errorf("asciiToUpper failed: %s", upper)
				}
				lower := asciiToLower("ABCxyz")
				if lower != "abcxyz" {
					t.Errorf("asciiToLower failed: %s", lower)
				}

				// Cookie & Proxy helpers
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api", nil)
				req.Header.Set("X-Forwarded-For", "192.168.1.50")
				SetHostCookie(rec, req, hostToken)
				SetPlayerCookie(rec, req, token)
				_ = IsHTTPS(req)
				_ = IsTrustedProxyAddr(req.RemoteAddr)

				// 2. IAP Assertion & Verifier edges
				proxySecret := []byte("r117-proxy-secret-material")
				now := time.Now()
				assertion := SignProxyAssertion(proxySecret, "dummy-iap-jwt", now)
				if !VerifyProxyAssertion(proxySecret, "dummy-iap-jwt", assertion, now) {
					t.Errorf("VerifyProxyAssertion failed")
				}
				if !verifier.IsAllowedEmail("admin1@example.com") {
					t.Errorf("IsAllowedEmail failed")
				}

				reqIAP, _ := http.NewRequestWithContext(ctx, http.MethodGet, "/api/test", nil)
				reqIAP.Header.Set("X-Goog-IAP-JWT-Assertion", "invalid.jwt.r117")
				_, _ = verifier.VerifyRequest(ctx, reqIAP)

				// 3. OAuth & Sanitization edges
				recOAuth := httptest.NewRecorder()
				reqOAuth := httptest.NewRequest(http.MethodGet, "/auth/google/start?return_to=/dashboard", nil)
				oauth.ClearSession(recOAuth, reqOAuth)
				_, _ = oauth.ReadSession(reqOAuth)

				_ = sanitizeOAuthError("some internal database error")
				_ = safeIAPError(context.DeadlineExceeded)
				_ = sanitizeReturnTo("/dashboard")
				_ = sanitizeHostHeader("quiz.example.com")

				tokRand, errRand := randomURLToken(16)
				if errRand != nil || len(tokRand) == 0 {
					t.Errorf("randomURLToken failed: %v", errRand)
				}

				// seal / open JSON with AAD
				data := map[string]string{"test": "r117"}
				sealed, errSeal := oauth.sealJSONWithAAD(data, "r117-aad")
				if errSeal == nil {
					var unsealed map[string]string
					_ = oauth.openJSONWithAAD(sealed, &unsealed, "r117-aad")
				}
			}
		}(i)
	}
	wg.Wait()
}
