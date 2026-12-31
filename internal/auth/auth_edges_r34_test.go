package auth

import (
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR34SubkeyAndSignerEdgeRace(t *testing.T) {
	master := []byte(strings.Repeat("AuthSecretR34", 4))
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			label := strings.Repeat("label", idx%3+1) + string(rune('A'+idx%26))
			sub := DeriveSubkey(master, label)
			if len(sub) != 32 {
				t.Errorf("expected 32-byte subkey, got %d", len(sub))
			}
			signer, err := NewSigner(string(sub))
			if err != nil {
				t.Errorf("NewSigner failed: %v", err)
				return
			}
			room := strings.Repeat("room", 4) + string(rune('0'+idx%10))
			tok := signer.SignPlayerWithTTL(room, strings.Repeat("user", 2), time.Minute*time.Duration(idx+1))
			if tok == "" {
				t.Error("expected token")
			}
			role, _, ok := signer.Verify(tok, room)
			if !ok || role != RolePlayer {
				t.Errorf("verify failed: ok=%v role=%v", ok, role)
			}
		}(i)
	}
	wg.Wait()
}

func TestAuthEdgesR34GoogleOAuthAndSanitizationRace(t *testing.T) {
	cfg := GoogleOAuthConfig{
		ClientID:     strings.Repeat("ClientIDR34", 3),
		ClientSecret: strings.Repeat("ClientSecretR34", 3),
		RedirectURL:  "https://example.org/callback",
	}
	oauth, err := NewGoogleOAuth(cfg)
	if err != nil {
		t.Fatalf("NewGoogleOAuth failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest("GET", "/start?return_to=/dashboard/"+strings.Repeat("test", idx%3+1), nil)
			rec := httptest.NewRecorder()
			oauth.HandleStart(nil).ServeHTTP(rec, req)

			errStr := sanitizeOAuthError(strings.Repeat("error", idx%4+1) + "_code")
			if errStr == "" {
				t.Error("expected sanitized error")
			}
		}(i)
	}
	wg.Wait()
}
