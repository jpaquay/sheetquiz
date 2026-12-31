package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR39AdvancedConcurrentOAuthAndSignerRace(t *testing.T) {
	master := []byte(strings.Repeat("AuthMasterSecretR39", 3))
	signer, err := NewSigner(string(DeriveSubkey(master, "r39-label")))
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}

	cfg := GoogleOAuthConfig{
		ClientID:     "test-client-id.apps.googleusercontent.com",
		ClientSecret: "test-client-secret-r39",
		RedirectURL:  "https://example.com/oauth/callback",
	}
	oauth, err := NewGoogleOAuth(cfg)
	if err != nil {
		t.Fatalf("NewGoogleOAuth failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			room := "roomR39"
			user := "userR39"
			tok := signer.SignPlayerWithTTL(room, user, time.Minute*10)
			if tok == "" {
				t.Error("empty token")
				return
			}
			role, parsedUser, ok := signer.Verify(tok, room)
			if !ok || role != RolePlayer || parsedUser != user {
				t.Errorf("verify failed: ok=%v role=%v user=%v", ok, role, parsedUser)
			}

			req := httptest.NewRequest(http.MethodGet, "/?return_to=/host", nil)
			req.Header.Set("X-Forwarded-Host", "example.com")
			req.Header.Set("X-Forwarded-Proto", "https")

			rec := httptest.NewRecorder()
			oauth.ClearSession(rec, req)

			sanHost := sanitizeHostHeader("example.com")
			if sanHost != "example.com" {
				t.Errorf("expected example.com, got %s", sanHost)
			}

			sanRet := sanitizeReturnTo("/host")
			if sanRet != "/host" {
				t.Errorf("expected /host, got %s", sanRet)
			}
		}(i)
	}
	wg.Wait()
}
