package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestGoogleOAuthNilReceiverAndCipherGuardsR50(t *testing.T) {
	var nilOAuth *GoogleOAuth
	var emptyOAuth GoogleOAuth

	startHandler := nilOAuth.HandleStart(nil)
	callbackHandler := nilOAuth.HandleCallback(nil)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if nilOAuth.Configured() {
				t.Errorf("(*GoogleOAuth)(nil).Configured() = true, want false")
			}
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/start", nil)
			if sess, ok := nilOAuth.ReadSession(req); ok || sess != nil {
				t.Errorf("(*GoogleOAuth)(nil).ReadSession() = (%v, %v), want (nil, false)", sess, ok)
			}
			nilOAuth.ClearSession(nil, req)
			rec := httptest.NewRecorder()
			nilOAuth.ClearSession(rec, req)
			if len(rec.Result().Cookies()) != 1 {
				t.Errorf("ClearSession expected 1 cookie header, got %d", len(rec.Result().Cookies()))
			}
			nilOAuth.revokeTokenBestEffort(context.Background(), "tok-placeholder")

			if _, err := nilOAuth.sealJSONWithAAD(map[string]string{"k": "v"}, oauthAADSession); err == nil {
				t.Errorf("(*GoogleOAuth)(nil).sealJSONWithAAD() expected error")
			}
			if _, err := emptyOAuth.sealJSONWithAAD(map[string]string{"k": "v"}, oauthAADSession); err == nil {
				t.Errorf("zero-value GoogleOAuth.sealJSONWithAAD() expected error")
			}
			var dst map[string]string
			if err := nilOAuth.openJSONWithAAD("abc", &dst, oauthAADSession); err == nil {
				t.Errorf("(*GoogleOAuth)(nil).openJSONWithAAD() expected error")
			}
			if err := emptyOAuth.openJSONWithAAD("abc", &dst, oauthAADSession); err == nil {
				t.Errorf("zero-value GoogleOAuth.openJSONWithAAD() expected error")
			}

			recStart := httptest.NewRecorder()
			startHandler(recStart, req)
			if recStart.Code != http.StatusServiceUnavailable {
				t.Errorf("nil HandleStart status = %d, want %d", recStart.Code, http.StatusServiceUnavailable)
			}
			recCB := httptest.NewRecorder()
			callbackHandler(recCB, req)
			if recCB.Code != http.StatusServiceUnavailable {
				t.Errorf("nil HandleCallback status = %d, want %d", recCB.Code, http.StatusServiceUnavailable)
			}
		}()
	}
	wg.Wait()
}

func TestGoogleOAuthReadSessionNilNowAndRandomTokenBoundsR50(t *testing.T) {
	t.Run("randomURLToken_bounds", func(t *testing.T) {
		for _, n := range []int{-8, -1, 0} {
			if tok, err := randomURLToken(n); err == nil || tok != "" {
				t.Fatalf("randomURLToken(%d) = (%q, %v), want empty string and error", n, tok, err)
			}
		}
		tok, err := randomURLToken(16)
		if err != nil || len(tok) == 0 {
			t.Fatalf("randomURLToken(16) = (%q, %v), want non-empty token", tok, err)
		}
	})

	t.Run("read_session_nil_now_fallback", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-r50.example.test",
			ClientSecret: "secret-r50-placeholder",
			CookieKey:    []byte("r50-cookie-master-key-for-tests!"),
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		g.now = nil

		sealed, err := g.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "host@example.test",
			AccessToken: "tok-r50-valid",
			ExpiresAt:   time.Now().UTC().Add(time.Hour).Unix(),
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})

		sess, ok := g.ReadSession(req)
		if !ok || sess == nil || sess.Email != "host@example.test" {
			t.Fatalf("ReadSession with nil now = (%+v, %v), want valid session", sess, ok)
		}
	})
}
