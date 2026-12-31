package auth

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r5AuthRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r5AuthRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestR5AuthAdminEmailsAndProxyEdges(t *testing.T) {
	t.Run("parse_admin_emails_edge_cases", func(t *testing.T) {
		m := ParseAdminEmails("  admin@example.com , , admin2@example.com,  ADMIN@EXAMPLE.COM  ,,")
		if len(m) != 2 {
			t.Errorf("expected 2 unique normalized admin emails, got %d: %+v", len(m), m)
		}
		if _, ok := m["admin@example.com"]; !ok {
			t.Error("expected admin@example.com in map")
		}
		if _, ok := m["admin2@example.com"]; !ok {
			t.Error("expected admin2@example.com in map")
		}

		emptyM := ParseAdminEmails("   ,, \t ")
		if len(emptyM) != 0 {
			t.Errorf("expected empty map for empty admin string, got %d", len(emptyM))
		}
	})

	t.Run("is_trusted_proxy_and_https_edges", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://example.com/", nil)
		req.TLS = &tls.ConnectionState{}
		if !IsHTTPS(req) {
			t.Error("expected IsHTTPS to return true when req.TLS is non-nil")
		}
		req2 := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		if IsHTTPS(req2) {
			t.Error("expected IsHTTPS to return false for plain HTTP request")
		}
	})
}

func TestR5AuthSignerAndProxyAssertionConcurrentRace(t *testing.T) {
	base := time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC)
	s, err := NewSigner("r5-secret-key-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	secret := []byte("r5-proxy-assertion-secret")
	iapJWT := "header.payload.signature"

	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			room := fmt.Sprintf("ROOM-%d", workerID)
			pid := fmt.Sprintf("player-%d", workerID)
			for j := 0; j < 50; j++ {
				tok := s.SignPlayerWithTTL(room, pid, time.Hour)
				if role, gotPID, ok := s.VerifyAt(tok, room, base); !ok || role != RolePlayer || gotPID != pid {
					errCh <- fmt.Errorf("verify failed for worker %d iter %d", workerID, j)
					return
				}

				assertion := SignProxyAssertion(secret, iapJWT, base)
				if !VerifyProxyAssertion(secret, iapJWT, assertion, base) {
					errCh <- fmt.Errorf("proxy assertion verify failed for worker %d iter %d", workerID, j)
					return
				}

				sub := DeriveSubkey(secret, room)
				if len(sub) == 0 {
					errCh <- fmt.Errorf("empty subkey for worker %d", workerID)
					return
				}
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestR5GoogleOAuthEdgeHandlers(t *testing.T) {
	var clock atomic.Int64
	base := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	clock.Store(base.UnixNano())

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client.example.test",
		ClientSecret: "secret",
		RedirectURL:  "https://quiz.example.test/callback",
		AuthURL:      "https://accounts.example.com/auth",
		TokenURL:     "https://accounts.example.com/token",
		UserInfoURL:  "https://accounts.example.com/userinfo",
		CookieKey:    []byte("r5-oauth-cookie-key-32bytes-long!!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/disconnect", nil)
	g.HandleDisconnect()(rec, req)
	resp := rec.Result()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 ok on disconnect, got %d", resp.StatusCode)
	}
}
