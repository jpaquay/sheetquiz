package voice

import (
	"context"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestVoiceHardenR95CloseHandleWSRaceHeavy(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r74TestQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("dummy-token-r95-signing-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	svc := NewService(Config{
		APIKey:             "dummy-token-r95",
		MaxConnsPerRoom:    32,
		MaxGlobalConns:     64,
		ClientPingInterval: 5 * time.Second,
		ClientPingTimeout:  2 * time.Second,
	})

	srv := httptest.NewServer(svc.HandleWS(hub, signer))
	defer srv.Close()

	wsURL := wsURLFromHTTP(srv.URL) + "/ws/voice?room=" + room.Code + "&token=" + hostTok

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, wsURL, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		}()
	}

	time.Sleep(10 * time.Millisecond)

	var closeWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			svc.Close()
		}()
	}
	closeWG.Wait()
	wg.Wait()

	svc.roomMu.Lock()
	total := svc.totalConns
	roomCount := len(svc.roomConns)
	svc.roomMu.Unlock()
	if total != 0 || roomCount != 0 {
		t.Fatalf("R95 regression: leaked slots after Close: total=%d rooms=%d", total, roomCount)
	}
}
