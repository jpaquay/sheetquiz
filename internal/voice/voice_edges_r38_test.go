package voice

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestVoiceEdgesR38ServiceAndBackoffRace(t *testing.T) {
	t.Run("service_slots_and_turn_control", func(t *testing.T) {
		cfg := Config{
			APIKey: strings.Repeat("x", 32),
		}
		svc := NewService(cfg)
		defer svc.Close()

		var wg sync.WaitGroup
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				rc := "ROOM" + string(rune('A'+(n%3)))
				_ = svc.acquireSlot(rc)
				svc.allowTurn(rc)
				svc.releaseSlot(rc)
			}(i)
		}
		wg.Wait()
	})

	t.Run("upstream_bridge_backoff_and_epochs", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 32)
		audioCh := make(chan outFrame, 32)
		writerDone := make(chan struct{})
		defer close(writerDone)

		cfg := Config{
			APIKey: strings.Repeat("y", 32),
		}
		bridge := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
		defer bridge.Close()

		var wg sync.WaitGroup
		for i := 1; i <= 10; i++ {
			wg.Add(1)
			go func(attempt int) {
				defer wg.Done()
				bo := bridge.reconnectBackoff(attempt)
				if bo <= 0 {
					t.Errorf("expected positive backoff, got %v", bo)
				}
				bridge.sendBinaryForEpoch([]byte{0x01, 0x02}, uint64(attempt))
			}(i)
		}
		wg.Wait()
	})
}

func TestVoiceEdgesR38WebSocketHandlerEdgeCases(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("z", 32),
	}
	svc := NewService(cfg)
	defer svc.Close()

	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()

	signer, err := auth.NewSigner(strings.Repeat("s", 32))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	t.Run("handle_ws_unauthorized_origin_or_method", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/voice/ws", nil)
		rec := httptest.NewRecorder()
		svc.HandleWS(hub, signer).ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Error("expected non-200 for POST /voice/ws")
		}
	})

	t.Run("handle_status_endpoint", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/voice/status", nil)
		rec := httptest.NewRecorder()
		svc.HandleStatus(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", rec.Code)
		}
	})
}
