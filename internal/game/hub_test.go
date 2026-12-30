package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func waitForMsgType(t *testing.T, ch <-chan []byte, wantType string, timeout time.Duration) {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				t.Fatalf("channel closed before receiving message type %q", wantType)
			}
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &probe); err == nil && probe.Type == wantType {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for message type %q", timeout, wantType)
		}
	}
}

func waitForRoomDone(t *testing.T, r *Room, timeout time.Duration) {
	t.Helper()
	select {
	case <-r.Done():
	case <-time.After(timeout):
		t.Fatalf("timed out after %v waiting for room %s to stop", timeout, r.Code)
	}
}

func isChannelClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestNewHubDefaultsAndBounds(t *testing.T) {
	t.Run("non-positive parameters fall back to defaults", func(t *testing.T) {
		hub := NewHubWithMaxRooms(0, 0, 0)
		defer hub.Close()

		if hub.ttl != 30*time.Minute {
			t.Fatalf("ttl = %v, want %v", hub.ttl, 30*time.Minute)
		}
		if hub.emptyTTL != DefaultEmptyRoomTTL {
			t.Fatalf("emptyTTL = %v, want %v", hub.emptyTTL, DefaultEmptyRoomTTL)
		}
		if hub.maxRooms != DefaultMaxRooms {
			t.Fatalf("maxRooms = %d, want %d", hub.maxRooms, DefaultMaxRooms)
		}
	})

	t.Run("negative parameters fall back to defaults", func(t *testing.T) {
		hub := NewHubWithMaxRooms(-time.Second, -time.Millisecond, -5)
		defer hub.Close()

		if hub.ttl != 30*time.Minute {
			t.Fatalf("ttl = %v, want %v", hub.ttl, 30*time.Minute)
		}
		if hub.emptyTTL != DefaultEmptyRoomTTL {
			t.Fatalf("emptyTTL = %v, want %v", hub.emptyTTL, DefaultEmptyRoomTTL)
		}
		if hub.maxRooms != DefaultMaxRooms {
			t.Fatalf("maxRooms = %d, want %d", hub.maxRooms, DefaultMaxRooms)
		}
	})

	t.Run("emptyTTL clamps to ttl when ttl is shorter than DefaultEmptyRoomTTL", func(t *testing.T) {
		shortTTL := 2 * time.Second
		hub := NewHub(shortTTL, time.Hour)
		defer hub.Close()

		if hub.ttl != shortTTL {
			t.Fatalf("ttl = %v, want %v", hub.ttl, shortTTL)
		}
		if hub.emptyTTL != shortTTL {
			t.Fatalf("emptyTTL = %v, want %v", hub.emptyTTL, shortTTL)
		}
		if hub.maxRooms != DefaultMaxRooms {
			t.Fatalf("maxRooms = %d, want %d", hub.maxRooms, DefaultMaxRooms)
		}
	})

	t.Run("emptyTTL caps at DefaultEmptyRoomTTL when ttl is longer", func(t *testing.T) {
		longTTL := 2 * time.Hour
		hub := NewHubWithMaxRooms(longTTL, time.Hour, 10)
		defer hub.Close()

		if hub.emptyTTL != DefaultEmptyRoomTTL {
			t.Fatalf("emptyTTL = %v, want %v", hub.emptyTTL, DefaultEmptyRoomTTL)
		}
		if hub.maxRooms != 10 {
			t.Fatalf("maxRooms = %d, want 10", hub.maxRooms)
		}
	})
}

func TestGenerateRoomCodeFormatAndAlphabet(t *testing.T) {
	if got, err := generateRoomCode(0); err != nil || got != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", got, err)
	}

	const samples = 200
	seen := make(map[string]struct{}, samples)
	for i := 0; i < samples; i++ {
		code, err := generateRoomCode(6)
		if err != nil {
			t.Fatalf("generateRoomCode(6): %v", err)
		}
		if len(code) != 6 {
			t.Fatalf("code length = %d, want 6 (%q)", len(code), code)
		}
		for _, ch := range code {
			if !strings.ContainsRune(roomCodeAlphabet, ch) {
				t.Fatalf("code %q contains disallowed character %q", code, ch)
			}
			if strings.ContainsRune("0O1IL", ch) {
				t.Fatalf("code %q contains visually ambiguous character %q", code, ch)
			}
		}
		seen[code] = struct{}{}
	}
	if len(seen) < samples-1 {
		t.Fatalf("expected nearly all %d generated codes to be unique, got %d unique", samples, len(seen))
	}
}

func TestHubCreateLookupAndCaseInsensitivity(t *testing.T) {
	hub := NewHub(5*time.Minute, time.Hour)
	defer hub.Close()

	quiz := newTestQuizSpec()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	if len(room.Code) != 6 {
		t.Fatalf("room.Code length = %d, want 6 (%q)", len(room.Code), room.Code)
	}
	if isChannelClosed(room.Done()) {
		t.Fatal("newly created room should be running")
	}

	info, err := room.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.RoomCode != room.Code || info.QuizTitle != quiz.Title {
		t.Fatalf("unexpected RoomInfo: %+v", info)
	}

	cases := []string{
		room.Code,
		strings.ToLower(room.Code),
		"  " + strings.ToLower(room.Code) + "\t\n",
		" " + room.Code + " ",
	}
	for _, query := range cases {
		got, ok := hub.GetRoom(query)
		if !ok || got != room {
			t.Fatalf("GetRoom(%q) = (%v, %v), want (%v, true)", query, got, ok, room)
		}
	}

	for _, missing := range []string{"", "   ", "ZZZZZZ", room.Code[:5]} {
		if got, ok := hub.GetRoom(missing); ok || got != nil {
			t.Fatalf("GetRoom(%q) = (%v, %v), want (nil, false)", missing, got, ok)
		}
	}

	// Verify unique codes across multiple rooms in the same hub.
	codes := map[string]struct{}{room.Code: {}}
	for i := 0; i < 40; i++ {
		r, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom %d: %v", i, err)
		}
		if _, dup := codes[r.Code]; dup {
			t.Fatalf("duplicate room code allocated: %q", r.Code)
		}
		codes[r.Code] = struct{}{}
	}
}

func TestHubMaxRoomsAndInlineExpirySweep(t *testing.T) {
	hub := NewHubWithMaxRooms(25*time.Millisecond, time.Hour, 3)
	defer hub.Close()

	quiz := newTestQuizSpec()
	created := make([]*Room, 0, 3)
	for i := 0; i < 3; i++ {
		r, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom %d: %v", i, err)
		}
		created = append(created, r)
	}

	if _, err := hub.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom at capacity err = %v, want ErrTooManyRooms", err)
	}

	// Wait past TTL; next CreateRoom should inline-sweep and stop all expired rooms.
	time.Sleep(40 * time.Millisecond)

	replacement, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom after TTL expiry: %v", err)
	}
	if _, ok := hub.GetRoom(replacement.Code); !ok {
		t.Fatalf("replacement room %s missing from hub", replacement.Code)
	}

	for _, old := range created {
		if _, ok := hub.GetRoom(old.Code); ok {
			t.Fatalf("expired room %s still registered in hub", old.Code)
		}
		waitForRoomDone(t, old, 2*time.Second)
	}
}

func TestHubBackgroundGCLoopEvictsExpiredRooms(t *testing.T) {
	hub := NewHub(25*time.Millisecond, 10*time.Millisecond)
	defer hub.Close()

	r, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := hub.GetRoom(r.Code); !ok {
			waitForRoomDone(t, r, 2*time.Second)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("background gcLoop did not evict expired room %s", r.Code)
}

func TestHubExpiryActiveVsEmptyRoom(t *testing.T) {
	ttl := 120 * time.Millisecond
	emptyTTL := 25 * time.Millisecond
	hub := NewHub(ttl, time.Hour)
	hub.emptyTTL = emptyTTL
	defer hub.Close()

	quiz := newTestQuizSpec()
	emptyRoom, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom empty: %v", err)
	}
	activeRoom, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom active: %v", err)
	}

	hostConn := &ClientConn{
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 16),
	}
	if !activeRoom.Register(hostConn) {
		t.Fatal("failed to register host on activeRoom")
	}
	waitForMsgType(t, hostConn.SendCh, "STATE_SYNC", 2*time.Second)

	// Past emptyTTL, before full ttl: only emptyRoom should be swept.
	time.Sleep(45 * time.Millisecond)
	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("first SweepExpired = %d, want 1", swept)
	}
	waitForRoomDone(t, emptyRoom, 2*time.Second)
	if _, ok := hub.GetRoom(emptyRoom.Code); ok {
		t.Fatal("emptyRoom should have been evicted")
	}
	if _, ok := hub.GetRoom(activeRoom.Code); !ok {
		t.Fatal("activeRoom should remain alive before full ttl")
	}

	// Past full ttl: even activeRoom with a connected host should be swept and closed.
	time.Sleep(110 * time.Millisecond)
	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("second SweepExpired = %d, want 1", swept)
	}
	waitForRoomDone(t, activeRoom, 2*time.Second)
	if _, ok := hub.GetRoom(activeRoom.Code); ok {
		t.Fatal("activeRoom should have been evicted after full ttl")
	}
	if !hostConn.closed.Load() {
		t.Fatal("expected hostConn to be closed when activeRoom was swept")
	}
}

func TestHubRoomJoinLeaveAndReconnectLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hub := NewHub(5*time.Minute, time.Hour)
	defer hub.Close()

	room, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Join and connect.
	player, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	conn1 := &ClientConn{
		ID:     player.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 32),
	}
	if !room.Register(conn1) {
		t.Fatal("Register conn1 failed")
	}
	waitForMsgType(t, conn1.SendCh, "STATE_SYNC", 2*time.Second)
	if got := room.ConnectedCount(); got != 1 {
		t.Fatalf("ConnectedCount after join = %d, want 1", got)
	}

	// Leave (disconnect): conn1 closes, ConnectedCount drops to 0, player marked offline.
	if !room.Unregister(conn1) {
		t.Fatal("Unregister conn1 failed")
	}
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info after leave: %v", err)
	}
	if !conn1.closed.Load() {
		t.Fatal("expected conn1 to be closed after Unregister")
	}
	if got := room.ConnectedCount(); got != 0 {
		t.Fatalf("ConnectedCount after leave = %d, want 0", got)
	}
	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != 1 || standings[0].Connected {
		t.Fatalf("expected 1 offline player, got %+v", standings)
	}

	// Lock room: cookieless nickname reclaim must fail, cookie reclaim must succeed.
	locked := true
	if !room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked}) {
		t.Fatal("failed to send HOST_LOCK")
	}
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info after lock: %v", err)
	}
	if _, _, err := room.JoinOrReclaimPlayer(ctx, "Alice", ""); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("cookieless reclaim while locked err = %v, want ErrRoomLocked", err)
	}

	reclaimed, ok, err := room.JoinOrReclaimPlayer(ctx, "Alice", player.ID)
	if err != nil || !ok || reclaimed.ID != player.ID {
		t.Fatalf("cookie reclaim = (%+v, %v, %v), want reclaimed ID %q", reclaimed, ok, err, player.ID)
	}

	// Re-registering with a new connection restores connectivity and emits STATE_SYNC.
	conn2 := &ClientConn{
		ID:     player.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 32),
	}
	if !room.Register(conn2) {
		t.Fatal("Register conn2 failed")
	}
	waitForMsgType(t, conn2.SendCh, "STATE_SYNC", 2*time.Second)
	if got := room.ConnectedCount(); got != 1 {
		t.Fatalf("ConnectedCount after reconnect = %d, want 1", got)
	}

	// Unlock and leave again: cookieless nickname reclaim now succeeds.
	locked = false
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked})
	room.Unregister(conn2)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info after unlock/leave: %v", err)
	}
	reclaimed2, ok, err := room.JoinOrReclaimPlayer(ctx, "alice", "")
	if err != nil || !ok || reclaimed2.ID != player.ID {
		t.Fatalf("unlocked nickname reclaim = (%+v, %v, %v), want reclaimed ID %q", reclaimed2, ok, err, player.ID)
	}
}

func TestHubRoomMultiTabJoinLeavePreservesConnectivity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hub := NewHub(5*time.Minute, time.Hour)
	hub.emptyTTL = 25 * time.Millisecond
	defer hub.Close()

	room, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p, err := room.JoinPlayer(ctx, "MultiTab")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	tab1 := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	tab2 := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.Register(tab1)
	room.Register(tab2)
	waitForMsgType(t, tab1.SendCh, "STATE_SYNC", 2*time.Second)
	waitForMsgType(t, tab2.SendCh, "STATE_SYNC", 2*time.Second)
	if got := room.ConnectedCount(); got != 2 {
		t.Fatalf("ConnectedCount with 2 tabs = %d, want 2", got)
	}

	// Closing tab1 must leave tab2 connected and player online, protecting room from empty sweep.
	room.Unregister(tab1)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !tab1.closed.Load() {
		t.Fatal("expected tab1 closed")
	}
	if tab2.closed.Load() {
		t.Fatal("expected tab2 to remain open")
	}
	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != 1 || !standings[0].Connected {
		t.Fatalf("expected player to stay Connected with tab2 open, got %+v", standings)
	}

	time.Sleep(40 * time.Millisecond)
	if swept := hub.SweepExpired(); swept != 0 {
		t.Fatalf("SweepExpired with tab2 still connected = %d, want 0", swept)
	}

	// Closing tab2 marks player offline and makes room eligible for emptyTTL sweep.
	room.Unregister(tab2)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info after closing tab2: %v", err)
	}
	if got := room.ConnectedCount(); got != 0 {
		t.Fatalf("ConnectedCount after closing tab2 = %d, want 0", got)
	}
	time.Sleep(40 * time.Millisecond)
	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("SweepExpired after all tabs disconnected = %d, want 1", swept)
	}
	waitForRoomDone(t, room, 2*time.Second)
}

func TestHubRoomKickedPlayerCannotReclaimOrReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hub := NewHub(5*time.Minute, time.Hour)
	defer hub.Close()

	room, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p, err := room.JoinPlayer(ctx, "KickedUser")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	conn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.Register(conn)
	waitForMsgType(t, conn.SendCh, "STATE_SYNC", 2*time.Second)

	if !room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p.ID}) {
		t.Fatal("failed to send HOST_KICK")
	}
	waitForMsgType(t, conn.SendCh, "KICKED", 2*time.Second)

	if _, ok, err := room.PlayerSession(ctx, p.ID); err != nil || ok {
		t.Fatalf("PlayerSession for kicked player = (%v, %v), want (false, nil)", ok, err)
	}

	retry := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
	if !room.Register(retry) {
		t.Fatal("Register retry enqueue failed")
	}
	waitForMsgType(t, retry.SendCh, "KICKED", 2*time.Second)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !retry.closed.Load() {
		t.Fatal("expected kicked retry connection to be closed")
	}
}

func TestHubConcurrentBroadcastAndDisconnectRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hub := NewHub(30*time.Second, 25*time.Millisecond)
	room, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	hostConn := &ClientConn{
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 64),
	}
	if !room.Register(hostConn) {
		t.Fatal("failed to register host")
	}

	var drainWG sync.WaitGroup
	drain := func(c *ClientConn) {
		drainWG.Add(1)
		go func() {
			defer drainWG.Done()
			for range c.SendCh {
			}
		}()
	}
	drain(hostConn)

	const numPlayers = 24
	playerIDs := make([]string, numPlayers)
	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("P_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		playerIDs[i] = p.ID
	}

	var allConnsMu sync.Mutex
	var allConns []*ClientConn
	allConns = append(allConns, hostConn)

	var wg sync.WaitGroup

	// Host goroutine triggers frequent broadcasts across questions/pause states.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: i % 3})
			if i%3 == 0 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			}
			time.Sleep(time.Millisecond)
		}
	}()

	// Players rapidly connect, receive broadcasts (some with tiny buffers), and disconnect.
	for i := 0; i < numPlayers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pid := playerIDs[idx]
			bufSize := 16
			if idx%4 == 0 {
				bufSize = 1 // Deliberately small to exercise slow-client drops under broadcast.
			}
			for round := 0; round < 6; round++ {
				c := &ClientConn{
					ID:     pid,
					Conn:   new(websocket.Conn),
					SendCh: make(chan []byte, bufSize),
				}
				allConnsMu.Lock()
				allConns = append(allConns, c)
				allConnsMu.Unlock()

				if idx%4 != 0 {
					drain(c)
				}
				if !room.Register(c) {
					c.closeSend()
					return
				}
				// Interleave inbound answer and lookup while broadcasts are in flight.
				room.SendInbound(InboundMsg{
					PlayerID:      pid,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: round % 3,
					Choice:        1,
				})
				_, _ = hub.GetRoom(strings.ToLower(room.Code))
				if round%2 == 0 {
					time.Sleep(time.Millisecond)
				}
				room.Unregister(c)
				if idx%4 == 0 {
					// Drain anything already buffered once unregistered.
					drain(c)
				}
			}
		}(i)
	}

	// Concurrent sweeper checks the active room doesn't panic/race during churn.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			hub.SweepExpired()
			time.Sleep(2 * time.Millisecond)
		}
	}()

	wg.Wait()

	// Closing the hub must stop the room and close every registered/active SendCh.
	hub.Close()
	waitForRoomDone(t, room, 2*time.Second)
	drainWG.Wait()

	if !isChannelClosed(hub.gcDone) {
		t.Fatal("expected gcDone to be closed after Hub.Close")
	}
	if _, ok := hub.GetRoom(room.Code); ok {
		t.Fatal("expected room removed from hub after Close")
	}

	allConnsMu.Lock()
	defer allConnsMu.Unlock()
	for i, c := range allConns {
		if !c.closed.Load() {
			t.Fatalf("conn %d (host=%v id=%q) was not closed during cleanup", i, c.IsHost, c.ID)
		}
	}
}

func TestHubCleanupInvariantsAndIdempotentClose(t *testing.T) {
	hub := NewHub(5*time.Minute, 10*time.Millisecond)

	// SweepExpired on empty hub returns 0.
	if got := hub.SweepExpired(); got != 0 {
		t.Fatalf("SweepExpired on empty hub = %d, want 0", got)
	}

	quiz := newTestQuizSpec()
	rooms := make([]*Room, 5)
	conns := make([]*ClientConn, 5)
	for i := range rooms {
		r, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom %d: %v", i, err)
		}
		rooms[i] = r
		c := &ClientConn{
			IsHost: true,
			Conn:   new(websocket.Conn),
			SendCh: make(chan []byte, 8),
		}
		if !r.Register(c) {
			t.Fatalf("Register host %d failed", i)
		}
		waitForMsgType(t, c.SendCh, "STATE_SYNC", 2*time.Second)
		conns[i] = c
	}

	// Concurrent repeated Close() calls must be idempotent and deadlock-free.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hub.Close()
		}()
	}
	wg.Wait()

	if !isChannelClosed(hub.gcDone) {
		t.Fatal("expected gcDone to be closed")
	}
	hub.mu.RLock()
	remaining := len(hub.rooms)
	hub.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected 0 rooms after Close, got %d", remaining)
	}
	for i, r := range rooms {
		waitForRoomDone(t, r, 2*time.Second)
		if _, ok := hub.GetRoom(r.Code); ok {
			t.Fatalf("room %d (%s) still retrievable after Close", i, r.Code)
		}
		if !conns[i].closed.Load() {
			t.Fatalf("host conn %d not closed after Hub.Close", i)
		}
	}
	if _, err := hub.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom after Close err = %v, want ErrRoomClosed", err)
	}
	if got := hub.SweepExpired(); got != 0 {
		t.Fatalf("SweepExpired after Close = %d, want 0", got)
	}
}

func TestHubConcurrentLifecycleInvariantsRace(t *testing.T) {
	hub := NewHubWithMaxRooms(40*time.Millisecond, 10*time.Millisecond, 25)
	quiz := newTestQuizSpec()

	var (
		roomsMu sync.Mutex
		created []*Room
		errs    atomic.Int32
		wg      sync.WaitGroup
	)

	const creators = 12
	const lookups = 6
	const sweepers = 3

	for i := 0; i < creators; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				r, err := hub.CreateRoom(quiz)
				if err != nil {
					if !errors.Is(err, ErrTooManyRooms) && !errors.Is(err, ErrRoomClosed) {
						errs.Add(1)
						t.Errorf("unexpected CreateRoom error: %v", err)
					}
					continue
				}
				roomsMu.Lock()
				created = append(created, r)
				roomsMu.Unlock()

				c := &ClientConn{
					IsHost: true,
					Conn:   new(websocket.Conn),
					SendCh: make(chan []byte, 4),
				}
				if r.Register(c) {
					go func(ch <-chan []byte) {
						for range ch {
						}
					}(c.SendCh)
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}

	for i := 0; i < lookups; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				roomsMu.Lock()
				var code string
				if len(created) > 0 {
					code = created[j%len(created)].Code
				}
				roomsMu.Unlock()
				if code != "" {
					_, _ = hub.GetRoom(strings.ToLower(code))
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}

	for i := 0; i < sweepers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				hub.SweepExpired()
				time.Sleep(2 * time.Millisecond)
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(25 * time.Millisecond)
		hub.Close()
	}()

	wg.Wait()

	if errs.Load() > 0 {
		t.Fatalf("encountered %d unexpected CreateRoom errors", errs.Load())
	}
	if !isChannelClosed(hub.gcDone) {
		t.Fatal("expected gcDone to be closed after Close")
	}
	hub.mu.RLock()
	remaining := len(hub.rooms)
	hub.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected hub.rooms to be empty after Close, got %d", remaining)
	}

	roomsMu.Lock()
	defer roomsMu.Unlock()
	for _, r := range created {
		waitForRoomDone(t, r, 2*time.Second)
		if _, ok := hub.GetRoom(r.Code); ok {
			t.Fatalf("room %s still present in hub after Close", r.Code)
		}
	}
}
