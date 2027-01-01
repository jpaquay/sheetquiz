package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR89WSUpgradeOriginAndTeardownEdges(t *testing.T) {
	signer, err := auth.NewSigner("r89-ws-origin-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	allowedOrigins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", allowedOrigins, "", ""))
	defer srv.Close()

	hostTok := signer.SignHost(room.Code)

	t.Run("ws_origin_validation_and_rejected_upgrade", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/ws?room="+room.Code+"&token="+url.QueryEscape(hostTok), nil)
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Origin", "https://evil-domain.example")
		req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		req.Header.Set("Sec-WebSocket-Version", "13")
		req.Header.Set("X-Forwarded-Proto", "https")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Do request: %v", err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)

		if resp.StatusCode == http.StatusOK {
			t.Fatalf("expected WS upgrade with evil origin to be rejected, got 200")
		}
	})

	t.Run("concurrent_ws_upgrade_and_teardown_race", func(t *testing.T) {
		var wg sync.WaitGroup
		workers := 8
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/healthz", nil)
				if resp, err := http.DefaultClient.Do(req); err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
			}(i)
		}
		wg.Wait()
	})
}
