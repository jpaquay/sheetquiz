package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// TestR68HubCloseConcurrentWithCreateSweepAndWSHandlers exercises concurrent
// CreateRoom, inline/background SweepExpired, GetRoom lookups, live handleWS
// connections, and double Hub.Close() under -race.
func TestR68HubCloseConcurrentWithCreateSweepAndWSHandlers(t *testing.T) {
	signer, err := auth.NewSigner("r68-hub-close-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	hub := game.NewHubWithMaxRooms(50*time.Millisecond, 15*time.Millisecond, 6)
	var limit int32 = 64
	tracker := &wsConnTracker{limit: &limit}

	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"

	var (
		roomsMu sync.Mutex
		rooms   []*game.Room
		wg      sync.WaitGroup
		stop    = make(chan struct{})
	)
	recordRoom := func(r *game.Room) {
		roomsMu.Lock()
		rooms = append(rooms, r)
		roomsMu.Unlock()
	}
	pickRoom := func() *game.Room {
		roomsMu.Lock()
		defer roomsMu.Unlock()
		if len(rooms) == 0 {
			return nil
		}
		return rooms[len(rooms)-1]
	}

	// Concurrent CreateRoom producers hitting maxRooms/inline expiry and eventual ErrRoomClosed.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				r, err := hub.CreateRoom(sheets.DemoQuiz())
				if err != nil {
					if errors.Is(err, game.ErrRoomClosed) {
						return
					}
					if errors.Is(err, game.ErrTooManyRooms) {
						time.Sleep(2 * time.Millisecond)
						continue
					}
					t.Errorf("unexpected CreateRoom error: %v", err)
					return
				}
				recordRoom(r)
				time.Sleep(2 * time.Millisecond)
			}
		}()
	}

	// Concurrent SweepExpired callers.
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = hub.SweepExpired()
					time.Sleep(3 * time.Millisecond)
				}
			}
		}()
	}

	// Concurrent GetRoom lookups across valid, normalized, and invalid codes.
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; ; j++ {
				select {
				case <-stop:
					return
				default:
				}
				switch (idx + j) % 3 {
				case 0:
					if r := pickRoom(); r != nil {
						_, _ = hub.GetRoom(" " + strings.ToLower(r.Code) + " ")
					}
				case 1:
					_, _ = hub.GetRoom("../bad")
				default:
					_, _ = hub.GetRoom("ZZZZZZ")
				}
			}
		}(i)
	}

	// Concurrent WS clients connecting and disconnecting while rooms expire and close.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				r := pickRoom()
				if r == nil {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				tok := signer.SignHost(r.Code)
				dialURL := wsBase + "?room=" + url.QueryEscape(r.Code) + "&token=" + url.QueryEscape(tok)
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				conn, _, err := websocket.Dial(ctx, dialURL, nil)
				if err == nil {
					_, _, _ = conn.Read(ctx)
					_ = conn.Close(websocket.StatusNormalClosure, "")
				}
				cancel()
			}
		}()
	}

	time.Sleep(80 * time.Millisecond)

	// Two concurrent Hub.Close() calls must synchronize cleanly on gcDone and stopWG.
	var closeWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			hub.Close()
		}()
	}
	closeWG.Wait()
	close(stop)
	wg.Wait()

	// Post-close CreateRoom must fail closed with ErrRoomClosed.
	if _, err := hub.CreateRoom(sheets.DemoQuiz()); !errors.Is(err, game.ErrRoomClosed) {
		t.Fatalf("CreateRoom after Close = %v, want ErrRoomClosed", err)
	}

	// Every room started before Close must have exited its actor loop.
	roomsMu.Lock()
	created := append([]*game.Room(nil), rooms...)
	roomsMu.Unlock()
	for _, r := range created {
		select {
		case <-r.Done():
		default:
			t.Fatalf("room %s still running after Hub.Close()", r.Code)
		}
	}

	// Wait briefly for in-flight WS handlers to finish unwinding after room shutdown.
	deadline := time.Now().Add(2 * time.Second)
	for tracker.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("tracker.active = %d after Hub.Close(), want 0", got)
	}
}

// TestR68WSEvictionReconnectAndTrackerInvariantUnderChurn verifies per-player
// connection cap eviction, KICKED delivery on reconnect after HOST_KICK, and
// zero leaked tracker slots or room connections after churn.
func TestR68WSEvictionReconnectAndTrackerInvariantUnderChurn(t *testing.T) {
	signer, err := auth.NewSigner("r68-ws-evict-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p1, err := room.JoinPlayer(context.Background(), "ChurnPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	var limit int32 = 32
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	hostTok := signer.SignHost(room.Code)
	p1Tok := signer.SignPlayer(room.Code, p1.ID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hostConn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(hostTok), nil)
	if err != nil {
		t.Fatalf("dial host: %v", err)
	}

	// Open more than MaxConnsPerPlayer connections for p1 to force oldest-conn eviction.
	totalConns := game.MaxConnsPerPlayer + 4
	pConns := make([]*websocket.Conn, 0, totalConns)
	for i := 0; i < totalConns; i++ {
		c, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(p1Tok), nil)
		if err != nil {
			t.Fatalf("dial player conn %d: %v", i, err)
		}
		pConns = append(pConns, c)
	}

	// Wait until room settles to at most host (1) + MaxConnsPerPlayer active conns.
	maxExpected := 1 + game.MaxConnsPerPlayer
	settleDeadline := time.Now().Add(2 * time.Second)
	for room.ConnectedCount() > maxExpected && time.Now().Before(settleDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := room.ConnectedCount(); got > maxExpected {
		t.Fatalf("room.ConnectedCount() = %d, want <= %d after eviction", got, maxExpected)
	}

	// Host kicks p1 while multiple tabs/reconnects may be in flight.
	kickMsg, _ := json.Marshal(map[string]string{
		"type":             "HOST_KICK",
		"target_player_id": p1.ID,
	})
	if err := hostConn.Write(ctx, websocket.MessageText, kickMsg); err != nil {
		t.Fatalf("write HOST_KICK: %v", err)
	}

	// Reconnect attempts with the kicked token must receive KICKED or close promptly.
	gotKicked := false
	for attempt := 0; attempt < 10 && !gotKicked; attempt++ {
		rc, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(p1Tok), nil)
		if err != nil {
			t.Fatalf("dial kicked reconnect %d: %v", attempt, err)
		}
		ok, err := readUntilMatch(ctx, rc, `"KICKED"`, 6)
		_ = rc.Close(websocket.StatusNormalClosure, "")
		if err == nil && ok {
			gotKicked = true
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !gotKicked {
		t.Fatal("expected KICKED frame on reconnect after HOST_KICK")
	}

	// Close all remaining sockets and confirm full teardown.
	for _, c := range pConns {
		_ = c.Close(websocket.StatusNormalClosure, "")
	}
	_ = hostConn.Close(websocket.StatusNormalClosure, "")

	teardownDeadline := time.Now().Add(2 * time.Second)
	for (room.ConnectedCount() != 0 || tracker.active.Load() != 0) && time.Now().Before(teardownDeadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := room.ConnectedCount(); got != 0 {
		t.Fatalf("final room.ConnectedCount() = %d, want 0", got)
	}
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("final tracker.active = %d, want 0", got)
	}
}

// TestR68JoinRateLimiterBurstSpoofedXFFDeterministic verifies exact burst
// enforcement and Retry-After across spoofed X-Forwarded-For prefixes with a
// frozen clock so concurrent -race runs are 100% deterministic.
func TestR68JoinRateLimiterBurstSpoofedXFFDeterministic(t *testing.T) {
	const burst = 12
	lim := newIPRateLimiter(burst, time.Minute)
	fixed := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	lim.nowFn = func() time.Time { return fixed }

	h := rateLimitMiddleware(lim, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))

	var (
		allowed  atomic.Int32
		rejected atomic.Int32
		badRetry atomic.Int32
		wg       sync.WaitGroup
	)
	for i := 0; i < burst*3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/rooms/ABCDEF/join", nil)
			req.RemoteAddr = "127.0.0.1:41234"
			req.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d, 203.0.113.77", (idx%250)+1))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			switch rec.Code {
			case http.StatusCreated:
				allowed.Add(1)
			case http.StatusTooManyRequests:
				rejected.Add(1)
				if rec.Header().Get("Retry-After") != "5" {
					badRetry.Add(1)
				}
			default:
				t.Errorf("unexpected status %d", rec.Code)
			}
		}(i)
	}
	wg.Wait()

	if got := allowed.Load(); got != burst {
		t.Fatalf("allowed = %d, want exact burst %d", got, burst)
	}
	if got := rejected.Load(); got != burst*2 {
		t.Fatalf("rejected = %d, want %d", got, burst*2)
	}
	if got := badRetry.Load(); got != 0 {
		t.Fatalf("429 responses missing Retry-After=5: %d", got)
	}
}
