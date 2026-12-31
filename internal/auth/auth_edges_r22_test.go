package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAuthEdgesR22GoogleOAuthAndRandomToken(t *testing.T) {
	keyMat := strings.Repeat("k", 32)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     strings.Repeat("c", 12),
		ClientSecret: strings.Repeat("s", 32),
		CookieKey:    []byte(keyMat),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !goAuth.Configured() {
		t.Error("expected GoogleOAuth to be configured")
	}

	req := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
	rec := httptest.NewRecorder()
	handler := goAuth.HandleStart(nil)
	handler(rec, req)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = goAuth.Configured()
			req2 := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
			rec2 := httptest.NewRecorder()
			goAuth.HandleStart(nil)(rec2, req2)

			data := map[string]string{"user": "test@example.com"}
			sealed, err := goAuth.sealJSON(data)
			if err == nil && sealed != "" {
				var decoded map[string]string
				_ = goAuth.openJSON(sealed, &decoded)
			}
		}(i)
	}
	wg.Wait()
}
