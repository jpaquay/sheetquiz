package main

import (
	"context"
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

func TestWSPingTimeoutEvictsUnresponsiveClientAndIdleRoomCleansUp(t *testing.T) {
	origInterval, origTimeout := wsPingInterval, wsPingTimeout
	wsPingInterval = 25 * time.Millisecond
	wsPingTimeout = 40 * time.Millisecond
	t.Cleanup(func() {
		wsPingInterval = origInterval
		wsPingTimeout = origTimeout
	})

	signer, err := auth.NewSigner("ping-cleanup-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(80*time.Millisecond, 20*time.Millisecond)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p1, err := room.JoinPlayer(context.Background(), "NoPong")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	var limit int32 = 16
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	reqPath := "/ws?room=" + url.QueryEscape(room.Code) + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, p1.ID))
	rawConn := dialRawUnreadWS(t, srv.Listener.Addr().String(), reqPath)
	defer rawConn.Close()

	// Wait until the peer is registered.
	deadline := time.Now().Add(2 * time.Second)
	for room.ConnectedCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := room.ConnectedCount(); got != 1 {
		t.Fatalf("expected connected count 1 before ping timeout, got %d", got)
	}

	// Concurrent readers hit hub while ping timeout disconnects the unresponsive peer.
	var wg sync.WaitGroup
	stopReaders := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
					_, _ = hub.GetRoom(room.Code)
					time.Sleep(2 * time.Millisecond)
				}
			}
		}()
	}

	// Server must evict the unresponsive client on ping timeout and release tracker slot.
	evictDeadline := time.Now().Add(3 * time.Second)
	for (room.ConnectedCount() != 0 || tracker.active.Load() != 0) && time.Now().Before(evictDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if room.ConnectedCount() != 0 {
		close(stopReaders)
		wg.Wait()
		t.Fatalf("expected unresponsive client evicted (connected=0), got %d", room.ConnectedCount())
	}
	if active := tracker.active.Load(); active != 0 {
		close(stopReaders)
		wg.Wait()
		t.Fatalf("expected wsConnTracker active=0 after ping timeout, got %d", active)
	}

	// Once abandoned, the hub gcLoop/SweepExpired must reap the room cleanly.
	sweepDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(sweepDeadline) {
		if _, ok := hub.GetRoom(room.Code); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(stopReaders)
	wg.Wait()

	if _, ok := hub.GetRoom(room.Code); ok {
		t.Fatalf("expected idle room %s to be cleaned up after ping timeout", room.Code)
	}
	select {
	case <-room.Done():
	case <-time.After(time.Second):
		t.Fatalf("room %s actor did not exit after hub sweep", room.Code)
	}
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("final tracker.active = %d, want 0", got)
	}
}
