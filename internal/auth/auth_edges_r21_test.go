package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestAuthEdgesR21GoogleOAuthAdvancedAndRace(t *testing.T) {
	keyMat := strings.Repeat("k", 32)
	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     strings.Repeat("c", 10),
		ClientSecret: strings.Repeat("s", 32),
		CookieKey:    []byte(keyMat),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data := map[string]string{"email": "test@example.com"}
	aad := strings.Repeat("a", 16)
	sealed, err := goAuth.sealJSONWithAAD(data, aad)
	if err != nil {
		t.Fatalf("unexpected seal error: %v", err)
	}

	var decoded map[string]string
	err = goAuth.openJSONWithAAD(sealed, &decoded, aad)
	if err != nil {
		t.Fatalf("unexpected open error: %v", err)
	}
	if decoded["email"] != "test@example.com" {
		t.Errorf("expected email test@example.com, got %q", decoded["email"])
	}

	wrongAAD := strings.Repeat("b", 16)
	err = goAuth.openJSONWithAAD(sealed, &decoded, wrongAAD)
	if err == nil {
		t.Error("expected error opening with incorrect AAD")
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _ = goAuth.sealJSONWithAAD(data, aad)
			_ = goAuth.Configured()
			req := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
			rec := httptest.NewRecorder()
			handler := goAuth.HandleStart(nil)
			handler(rec, req)
		}(i)
	}
	wg.Wait()
}
