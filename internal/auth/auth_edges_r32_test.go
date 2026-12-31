package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR32SignerAndTokenExtremesRace(t *testing.T) {
	secret := strings.Repeat("A", 32)
	signer, err := NewSigner(secret)
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}

	room := strings.Repeat("X", 12)
	playerId := strings.Repeat("user", 4)

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			token := signer.SignPlayerWithTTL(room, playerId, time.Duration(idx+1)*time.Minute)
			if token == "" {
				t.Errorf("expected token for iteration %d", idx)
				return
			}
			role, pid, ok := signer.Verify(token, room)
			if !ok || role != RolePlayer || pid != playerId {
				t.Errorf("Verify failed for iteration %d: ok=%v role=%v pid=%v", idx, ok, role, pid)
			}
		}(i)
	}
	wg.Wait()
}

func TestAuthEdgesR32GoogleOAuthAndSessionHelpersRace(t *testing.T) {
	cfg := GoogleOAuthConfig{
		ClientID:     strings.Repeat("C", 16),
		ClientSecret: strings.Repeat("S", 16),
		RedirectURL:  "https://example.com/callback",
	}

	oauth, err := NewGoogleOAuth(cfg)
	if err != nil {
		t.Fatalf("NewGoogleOAuth failed: %v", err)
	}
	if oauth == nil {
		t.Fatal("expected non-nil GoogleOAuth")
	}

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			state := strings.Repeat("s", 16) + string(rune('a'+idx%26))
			nonce := strings.Repeat("n", 16)
			cookie := http.Cookie{
				Name:   "sq_oauth_state",
				Value:  state + "." + nonce,
				MaxAge: 300,
			}
			req := httptest.NewRequest("GET", "/callback?state="+state+"&code=dummycode", nil)
			req.AddCookie(&cookie)
			rec := httptest.NewRecorder()

			oauth.HandleCallback(nil).ServeHTTP(rec, req)
		}(i)
	}
	wg.Wait()
}
