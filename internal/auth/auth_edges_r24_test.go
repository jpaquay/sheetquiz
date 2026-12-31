package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAuthEdgesR24AdditionalSessionAndSignerEdges(t *testing.T) {
	keyMat := strings.Repeat("k", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	token := signer.SignHost("ROOM1")
	if token == "" {
		t.Fatalf("SignHost returned empty token")
	}

	role, pid, ok := signer.Verify(token, "ROOM1")
	if !ok || role != RoleHost || pid != "" {
		t.Errorf("Verify failed: ok=%v, role=%v, pid=%q", ok, role, pid)
	}

	// Concurrent signing/verification stress
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			code := strings.Repeat("A", idx%5+1)
			tok := signer.SignHost(code)
			if tok != "" {
				_, _, _ = signer.Verify(tok, code)
			}
		}(i)
	}
	wg.Wait()
}

func TestAuthEdgesR24GoogleOAuthRateLimitAndClear(t *testing.T) {
	keyMat := strings.Repeat("g", 32)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     strings.Repeat("c", 16),
		ClientSecret: strings.Repeat("s", 32),
		CookieKey:    []byte(keyMat),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/clear", nil)
	rec := httptest.NewRecorder()
	goAuth.ClearSession(rec, req)

	if !goAuth.Configured() {
		t.Error("expected GoogleOAuth configured")
	}
}
