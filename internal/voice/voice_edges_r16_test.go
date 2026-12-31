package voice

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestVoiceEdgesR16BridgeAndBackoffEdges(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	bridge := newUpstreamBridge(cfg, make(chan outFrame, 1), make(chan outFrame, 1), make(chan struct{}))
	defer bridge.Close()

	// Speak with canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := bridge.Speak(ctx, "en-US", "Puck", "hello", 1, 123)
	if err == nil {
		t.Error("expected error when speaking with canceled context")
	}

	// Test reconnectBackoff bounds
	bo1 := bridge.reconnectBackoff(1)
	bo5 := bridge.reconnectBackoff(5)
	bo20 := bridge.reconnectBackoff(20)
	if bo1 <= 0 || bo5 <= bo1 || bo20 < bo5 {
		t.Errorf("unexpected backoff progression: %v, %v, %v", bo1, bo5, bo20)
	}
}

func TestVoiceEdgesR16HandleWSEdges(t *testing.T) {
	svc := NewService(Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	})
	defer svc.Close()

	hub := game.NewHub(time.Minute, time.Minute)
	signer, err := auth.NewSigner(strings.Repeat("s", 32))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	// HandleWS without websocket upgrade (missing upgrade header)
	req := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM1&token=abc", nil)
	rec := httptest.NewRecorder()
	handler := svc.HandleWS(hub, signer)
	handler.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK {
		t.Error("expected non-200 or error for non-websocket request to HandleWS")
	}
}
