package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR27SignerAndCookieEdges(t *testing.T) {
	keyMat := strings.Repeat("a", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	room := strings.Repeat("R", 10)
	token := signer.SignPlayerWithTTL(room, strings.Repeat("p", 8), time.Hour)
	if token == "" {
		t.Fatal("expected non-empty token")
	}

	role, pid, ok := signer.Verify(token, room)
	if !ok || role != RolePlayer || pid != strings.Repeat("p", 8) {
		t.Errorf("Verify failed: ok=%v role=%v pid=%q", ok, role, pid)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	SetPlayerCookie(rec, req, token)

	reqVerify := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, cookie := range rec.Result().Cookies() {
		reqVerify.AddCookie(cookie)
	}

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			code := strings.Repeat("X", idx%4+1)
			tok := signer.SignHostWithTTL(code, time.Minute)
			if tok != "" {
				_, _, _ = signer.Verify(tok, code)
			}
		}(i)
	}
	wg.Wait()
}

func TestAuthEdgesR27GoogleOAuthConfigAndSanitization(t *testing.T) {
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     strings.Repeat("c", 20),
		ClientSecret: strings.Repeat("s", 32),
		CookieKey:    []byte(strings.Repeat("k", 32)),
		RedirectURL:  "http://localhost/auth/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	if !oauth.Configured() {
		t.Error("expected oauth configured")
	}

	sanitizedErr := sanitizeOAuthError(strings.Repeat("error_code_details", 3))
	if sanitizedErr == "" {
		t.Error("expected non-empty sanitized error")
	}

	sanitizedHost := sanitizeHostHeader("sub." + strings.Repeat("a", 10) + ".com:8080")
	if sanitizedHost == "" {
		t.Error("expected non-empty sanitized host")
	}
}
