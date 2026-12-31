package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR18RandomURLTokenAndAAD(t *testing.T) {
	keyMat := strings.Repeat("k", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	tok1, _ := randomURLToken(32)
	tok2, _ := randomURLToken(32)
	if tok1 == "" || tok2 == "" || tok1 == tok2 {
		t.Errorf("unexpected randomURLToken results: %q, %q", tok1, tok2)
	}

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "test-client-id",
		ClientSecret: strings.Repeat("c", 32),
		CookieKey:    signer.KeyMaterial(),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	data := map[string]string{"test": "value"}
	aad1 := "aad-one"
	aad2 := "aad-two"

	sealed, err := goAuth.sealJSONWithAAD(data, aad1)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var out map[string]string
	err = goAuth.openJSONWithAAD(sealed, &out, aad1)
	if err != nil {
		t.Fatalf("openJSONWithAAD with correct AAD: %v", err)
	}

	err = goAuth.openJSONWithAAD(sealed, &out, aad2)
	if err == nil {
		t.Error("expected error opening JSON with mismatched AAD")
	}
}

func TestAuthEdgesR18GoogleOAuthHandleStartAndRace(t *testing.T) {
	keyMat := strings.Repeat("g", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "test-client-id",
		ClientSecret: strings.Repeat("c", 32),
		CookieKey:    signer.KeyMaterial(),
		RedirectURL:  "http://localhost/callback",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/auth/google/start?return_to=/quiz", nil)
	rec := httptest.NewRecorder()
	goAuth.HandleStart(nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusFound && rec.Code != http.StatusTemporaryRedirect {
		t.Errorf("expected redirect status, got %d", rec.Code)
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = randomURLToken(32)
			_ = signer.SignHostWithTTL("room1", time.Hour)
			_ = goAuth.Configured()
		}(i)
	}
	wg.Wait()
}
