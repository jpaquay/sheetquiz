package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR58Edges(t *testing.T) {
	t.Run("signer_and_subkey_edges", func(t *testing.T) {
		sub := DeriveSubkey([]byte("r58-master-key"), "r58-label")
		if len(sub) == 0 {
			t.Fatal("DeriveSubkey returned empty")
		}
		signer, err := NewSigner("r58-secret")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		if km := signer.KeyMaterial(); len(km) == 0 {
			t.Fatal("KeyMaterial returned empty")
		}

		tokHost := signer.SignHost("R58ROOM")
		if tokHost == "" {
			t.Fatal("SignHost returned empty")
		}
		role, pid, ok := signer.Verify(tokHost, "R58ROOM")
		if !ok || role != RoleHost || pid != "" {
			t.Fatalf("Verify host failed: role=%v pid=%v ok=%v", role, pid, ok)
		}

		tokPlayer := signer.SignPlayer("R58ROOM", "player-r58")
		if tokPlayer == "" {
			t.Fatal("SignPlayer returned empty")
		}
		roleP, pidP, okP := signer.Verify(tokPlayer, "R58ROOM")
		if !okP || roleP != RolePlayer || pidP != "player-r58" {
			t.Fatalf("Verify player failed: role=%v pid=%v ok=%v", roleP, pidP, okP)
		}

		// Test VerifyAt with expired time
		_, _, okExp := signer.VerifyAt(tokHost, "R58ROOM", time.Now().Add(48*time.Hour))
		if okExp {
			t.Fatal("VerifyAt should fail on expired token")
		}
	})

	t.Run("google_oauth_methods_and_errors", func(t *testing.T) {
		oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-id-r58",
			ClientSecret: "client-sec-r58",
			CookieKey:    []byte("cookie-key-r58-32-bytes-long-padding"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		if !oauth.Configured() {
			t.Fatal("GoogleOAuth should be configured")
		}

		// seal/open JSON with AAD
		sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "user@r58.local",
			AccessToken: "dummy-token-r58",
			ExpiresAt:   time.Now().Add(time.Hour).Unix(),
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}

		var sess GoogleOAuthSession
		if err := oauth.openJSONWithAAD(sealed, &sess, oauthAADSession); err != nil {
			t.Fatalf("openJSONWithAAD: %v", err)
		}
		if sess.Email != "user@r58.local" {
			t.Fatalf("openJSONWithAAD email = %q", sess.Email)
		}

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{
			Name:  GoogleOAuthCookieName,
			Value: sealed,
		})
		readSess, ok := oauth.ReadSession(req)
		if !ok || readSess == nil {
			t.Fatal("ReadSession failed")
		}

		rec := httptest.NewRecorder()
		oauth.ClearSession(rec, req)
		if rec.Result().Cookies()[0].MaxAge != -1 {
			t.Fatal("ClearSession did not clear cookie")
		}

		// revoke token best effort
		oauth.revokeTokenBestEffort(context.Background(), "dummy-token-r58")
	})
}

func TestAuthHardenR58ConcurrencyRace(t *testing.T) {
	signer, _ := NewSigner("r58-signer")
	oauth, _ := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r58",
		ClientSecret: "sec-r58",
	})

	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				hSig := signer.SignHost("ROOM58")
				_, _, _ = signer.Verify(hSig, "ROOM58")
				pSig := signer.SignPlayer("ROOM58", "p58")
				_, _, _ = signer.Verify(pSig, "ROOM58")
				_ = oauth.Configured()
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				_, _ = oauth.ReadSession(req)
			}
		}(g)
	}
	wg.Wait()
}
