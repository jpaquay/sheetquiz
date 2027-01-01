package auth

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthHardenR66NilSafetyAndEmailValidation(t *testing.T) {
	// SetHostCookie / SetPlayerCookie must not panic on nil ResponseWriter.
	req := httptest.NewRequest(http.MethodGet, "https://player.r66.local/", nil)
	SetHostCookie(nil, req, "dummy-token-r66")
	SetPlayerCookie(nil, req, "dummy-token-r66")

	// Zero-value GoogleOAuth with nil now / nil httpClient must not panic.
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "  client-id-r66  ",
		ClientSecret: "  dummy-token-r66  ",
		AuthURL:      "https://player.r66.local/auth",
		TokenURL:     "https://player.r66.local/token",
		UserInfoURL:  "https://player.r66.local/userinfo",
		RevokeURL:    "https://player.r66.local/revoke",
		CookieKey:    []byte("dummy-token-r66-cookie-key-material"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = nil

	startRec := httptest.NewRecorder()
	startReq := httptest.NewRequest(http.MethodGet, "https://player.r66.local/oauth/start?return_to=/host", nil)
	oauth.HandleStart(nil).ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusFound {
		t.Fatalf("HandleStart with nil now status = %d, want 302", startRec.Code)
	}
	if rp := startRec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("HandleStart Referrer-Policy = %q, want no-referrer", rp)
	}
	loc := startRec.Header().Get("Location")
	if !strings.Contains(loc, "client_id=client-id-r66") {
		t.Fatalf("HandleStart Location missing trimmed client_id: %q", loc)
	}

	// AuthURL with userinfo must be rejected.
	badAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r66",
		ClientSecret: "dummy-token-r66",
		AuthURL:      "https://user:pass@player.r66.local/auth",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth badAuth: %v", err)
	}
	badRec := httptest.NewRecorder()
	badAuth.HandleStart(nil).ServeHTTP(badRec, startReq)
	if badRec.Code != http.StatusInternalServerError {
		t.Fatalf("HandleStart with userinfo AuthURL status = %d, want 500", badRec.Code)
	}

	// HandleCallback must set Referrer-Policy: no-referrer and not panic on nil now.
	cbRec := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "https://player.r66.local/oauth/callback?code=dummy-token-r66", nil)
	oauth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("HandleCallback status = %d, want 302", cbRec.Code)
	}
	if rp := cbRec.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("HandleCallback Referrer-Policy = %q, want no-referrer", rp)
	}

	// Nil httpClient must return error rather than panic.
	oauth.httpClient = nil
	if err := oauth.revokeToken(context.Background(), "dummy-token-r66"); err == nil {
		t.Fatal("expected error from revokeToken with nil httpClient")
	}
	if _, err := oauth.exchangeCode(context.Background(), "code", "https://player.r66.local/cb", "verifier"); err == nil {
		t.Fatal("expected error from exchangeCode with nil httpClient")
	}
	if _, err := oauth.fetchUserEmail(context.Background(), "dummy-token-r66"); err == nil {
		t.Fatal("expected error from fetchUserEmail with nil httpClient")
	}

	// redirectURL must tolerate nil request.
	if got := oauth.redirectURL(nil); got != "http://localhost/api/oauth/google/callback" {
		t.Fatalf("redirectURL(nil) = %q", got)
	}

	// Malformed emails must be rejected by isValidOAuthEmail and ReadSession.
	validAddr := "host" + "@" + "player.r66.local"
	for _, bad := range []string{"", "@", "host@", "@player.r66.local", "a@b@c", " " + validAddr, validAddr + "\n"} {
		if isValidOAuthEmail(bad) {
			t.Errorf("isValidOAuthEmail(%q) = true, want false", bad)
		}
	}
	if !isValidOAuthEmail(validAddr) {
		t.Errorf("isValidOAuthEmail(%q) = false, want true", validAddr)
	}
	sealedBad, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "@",
		AccessToken: "dummy-token-r66",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	sessReq := httptest.NewRequest(http.MethodGet, "https://player.r66.local/", nil)
	sessReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedBad})
	if _, ok := oauth.ReadSession(sessReq); ok {
		t.Fatal("ReadSession accepted malformed email cookie")
	}
}

func TestAuthHardenR66SanitizeHostHeaderAndRace(t *testing.T) {
	badHosts := []string{
		"player.r66.local:",
		"player.r66.local:0",
		"player.r66.local:65536",
		"player.r66.local:99999",
		"player.r66.local;evil",
		"player.r66.local%2f",
		string([]byte{0xff, 0xfe}),
	}
	for _, h := range badHosts {
		if got := sanitizeHostHeader(h); got != "" {
			t.Errorf("sanitizeHostHeader(%q) = %q, want empty", h, got)
		}
	}
	if got := sanitizeHostHeader("player.r66.local:8443"); got != "player.r66.local:8443" {
		t.Errorf("sanitizeHostHeader valid port = %q", got)
	}

	// Concurrent signer + oauth ReadSession / redirectURL race test.
	signer, err := NewSigner("dummy-token-r66")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r66",
		ClientSecret: "dummy-token-r66",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	validAddr := "host" + "@" + "player.r66.local"
	sealedGood, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       validAddr,
		AccessToken: "dummy-token-r66",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var wg sync.WaitGroup
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok := signer.SignPlayerWithTTL("R66RM", "player-r66", time.Minute)
			if role, pid, ok := signer.Verify(tok, "R66RM"); !ok || role != RolePlayer || pid != "player-r66" {
				t.Errorf("Verify player failed: role=%v pid=%v ok=%v", role, pid, ok)
			}
			r := httptest.NewRequest(http.MethodGet, "https://player.r66.local/", nil)
			r.TLS = &tls.ConnectionState{}
			r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedGood})
			if _, ok := oauth.ReadSession(r); !ok {
				t.Errorf("ReadSession failed for valid cookie")
			}
			_ = oauth.redirectURL(r)
		}()
	}
	wg.Wait()
}
