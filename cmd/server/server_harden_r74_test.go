package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
	"github.com/jpaquay/sheetquiz/internal/voice"
)

func TestServerHardenR74CrossLayerHubVoiceAndWSClose(t *testing.T) {
	signer, err := auth.NewSigner("dummy-token-r74-cross-layer")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	player, err := room.JoinPlayer(context.Background(), "player.r74")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	voiceSvc := voice.NewService(voice.Config{
		APIKey:             "dummy-token-r74",
		MaxConnsPerRoom:    2,
		MaxGlobalConns:     4,
		ClientPingInterval: 10 * time.Second,
		ClientPingTimeout:  2 * time.Second,
	})
	defer voiceSvc.Close()

	limit := int32(16)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	mux.Handle("GET /ws/voice", voiceSvc.HandleWS(hub, signer))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")
	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, player.ID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Connect both game /ws (host + player) and /ws/voice (host) to the same room.
	gameHost := dialWSTestClient(t, ctx, wsBase+"/ws?room="+url.QueryEscape(room.Code)+"&token="+url.QueryEscape(hostTok), nil)
	defer gameHost.close()
	gameHost.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	gamePlayer := dialWSTestClient(t, ctx, wsBase+"/ws?room="+url.QueryEscape(room.Code)+"&token="+url.QueryEscape(playerTok), nil)
	defer gamePlayer.close()
	gamePlayer.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "player lobby")

	voiceConn, _, err := websocket.Dial(ctx, wsBase+"/ws/voice?room="+url.QueryEscape(room.Code)+"&token="+url.QueryEscape(hostTok), nil)
	if err != nil {
		t.Fatalf("Dial /ws/voice: %v", err)
	}
	defer voiceConn.CloseNow()
	if _, _, err := voiceConn.Read(ctx); err != nil {
		t.Fatalf("Read initial voice frame: %v", err)
	}

	voiceDone := make(chan error, 1)
	go func() {
		_, _, rerr := voiceConn.Read(ctx)
		voiceDone <- rerr
	}()

	// Close hub and voice service concurrently (mirroring overlapping shutdown/teardown).
	var closeWG sync.WaitGroup
	closeWG.Add(2)
	go func() {
		defer closeWG.Done()
		hub.Close()
	}()
	go func() {
		defer closeWG.Done()
		voiceSvc.Close()
	}()
	closeWG.Wait()

	// Game WS clients must unwind and tracker must reach zero.
	for name, tc := range map[string]*wsTestClient{"host": gameHost, "player": gamePlayer} {
		select {
		case <-tc.doneCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for %s /ws close", name)
		}
	}
	waitWSActiveZero(t, tracker, 3*time.Second)

	// Voice WS must also terminate promptly.
	select {
	case err := <-voiceDone:
		if err == nil {
			t.Fatal("expected /ws/voice close error after hub/voice Close")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for /ws/voice close")
	}

	// Post-shutdown /ws/voice upgrade must fail closed.
	resp, err := http.Get(srv.URL + "/ws/voice?room=" + url.QueryEscape(room.Code) + "&token=" + url.QueryEscape(hostTok))
	if err != nil {
		t.Fatalf("GET /ws/voice after close: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound && resp.StatusCode != http.StatusGone && resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("post-close /ws/voice status = %d, want 404/410/503", resp.StatusCode)
	}
}

func TestServerHardenR74WSMsgRateLimiterBackwardClock(t *testing.T) {
	lim := newWSMsgRateLimiter(false)
	lim.burst = 1
	lim.ratePerS = 0.1
	lim.tokens = 1
	orig := time.Now().Add(time.Minute)
	lim.lastSeen = orig

	if !lim.allow() {
		t.Fatal("first message should be allowed")
	}
	if lim.allow() {
		t.Fatal("second message with backward clock must be rejected")
	}
	if !lim.lastSeen.Equal(orig) {
		t.Fatalf("wsMsgRateLimiter.lastSeen regressed: got %v, want %v", lim.lastSeen, orig)
	}
}
