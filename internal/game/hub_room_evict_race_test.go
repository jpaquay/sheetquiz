package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestHubCreateRoomNilQuizAndStopWGBarrier(t *testing.T) {
	hub := NewHubWithMaxRooms(10*time.Minute, time.Hour, 2)
	defer hub.Close()

	if r, err := hub.CreateRoom(nil); err == nil || r != nil {
		t.Fatalf("CreateRoom(nil) = (%v, %v), want (nil, error)", r, err)
	}

	quiz := newTestQuizSpec()
	roomA, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom A: %v", err)
	}
	roomB, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom B: %v", err)
	}

	// Inline eviction stops expired roomA even when codeGen fails after collecting expired rooms.
	setRoomLastActivity(roomA, time.Now().UTC().Add(-15*time.Minute))
	sentinel := errors.New("boom")
	hub.mu.Lock()
	hub.codeGen = func(int) (string, error) { return "", sentinel }
	hub.mu.Unlock()

	if r, err := hub.CreateRoom(quiz); !errors.Is(err, sentinel) || r != nil {
		t.Fatalf("CreateRoom with failing codeGen = (%v, %v), want (nil, %v)", r, err, sentinel)
	}
	waitForRoomDone(t, roomA, 2*time.Second)
	if _, ok := hub.GetRoom(roomA.Code); ok {
		t.Fatal("expired roomA should have been evicted even when codeGen failed")
	}
	if _, ok := hub.GetRoom(roomB.Code); !ok {
		t.Fatal("non-expired roomB should survive inline eviction failure")
	}

	// Verify Hub.Close() waits for any in-flight SweepExpired() stop via stopWG.
	setRoomLastActivity(roomB, time.Now().UTC().Add(-15*time.Minute))
	sweepDone := make(chan int, 1)
	closeDone := make(chan struct{})
	go func() {
		sweepDone <- hub.SweepExpired()
	}()
	go func() {
		hub.Close()
		close(closeDone)
	}()

	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Hub.Close() hung waiting for in-flight sweep")
	}
	if !isChannelClosed(roomB.Done()) {
		t.Fatal("roomB still running after Hub.Close() returned")
	}
	select {
	case <-sweepDone:
	case <-time.After(2 * time.Second):
		t.Fatal("SweepExpired() hung after Hub.Close()")
	}
}

func TestHubConcurrentCloseWaitsForAllRooms(t *testing.T) {
	quiz := newTestQuizSpec()
	for iter := 0; iter < 10; iter++ {
		hub := NewHubWithMaxRooms(10*time.Minute, time.Hour, 16)
		rooms := make([]*Room, 8)
		for i := range rooms {
			r, err := hub.CreateRoom(quiz)
			if err != nil {
				t.Fatalf("iter %d CreateRoom %d: %v", iter, i, err)
			}
			rooms[i] = r
		}

		const callers = 8
		ready := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(callers)
		for c := 0; c < callers; c++ {
			go func(idx int) {
				defer wg.Done()
				<-ready
				hub.Close()
				for _, r := range rooms {
					if !isChannelClosed(r.Done()) {
						t.Errorf("iter %d caller %d: Hub.Close() returned while room %s was still running", iter, idx, r.Code)
					}
				}
				if !isChannelClosed(hub.gcDone) {
					t.Errorf("iter %d caller %d: Hub.Close() returned before gcDone closed", iter, idx)
				}
			}(c)
		}
		close(ready)
		wg.Wait()

		if _, err := hub.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("iter %d CreateRoom after Close err = %v, want ErrRoomClosed", iter, err)
		}
		if swept := hub.SweepExpired(); swept != 0 {
			t.Fatalf("iter %d SweepExpired after Close = %d, want 0", iter, swept)
		}
	}
}

func TestRoomPlayerIDCollisionKickedRetryAndExhaustion(t *testing.T) {
	quiz := newTestQuizSpec()

	t.Run("skips empty existing and kicked IDs without overwriting state", func(t *testing.T) {
		r := NewRoom("PID001", quiz)
		first, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("handleJoin Alice: %v", err)
		}
		r.Players[first.ID].Score = 777
		kickedID := "kicked-id-sentinel"
		r.kickedIDs[kickedID] = struct{}{}

		seq := []string{"", "   ", first.ID, kickedID, "fresh-unique-id"}
		var idx int
		r.playerIDGen = func() (string, error) {
			id := seq[idx]
			idx++
			return id, nil
		}

		second, err := r.handleJoin("Bob")
		if err != nil {
			t.Fatalf("handleJoin Bob: %v", err)
		}
		if second.ID != "fresh-unique-id" {
			t.Fatalf("Bob ID = %q, want %q", second.ID, "fresh-unique-id")
		}
		if idx != len(seq) {
			t.Fatalf("playerIDGen calls = %d, want %d", idx, len(seq))
		}
		if r.Players[first.ID].Score != 777 || r.Players[first.ID].Name != "Alice" {
			t.Fatalf("existing player Alice was overwritten: %+v", r.Players[first.ID])
		}
		if len(r.Players) != 2 {
			t.Fatalf("player count = %d, want 2", len(r.Players))
		}
	})

	t.Run("exhausts retries without mutating players or nextPublicID", func(t *testing.T) {
		r := NewRoom("PID002", quiz)
		first, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("handleJoin Alice: %v", err)
		}
		beforePublicID := r.nextPublicID
		var calls int
		r.playerIDGen = func() (string, error) {
			calls++
			return first.ID, nil
		}

		if _, err := r.handleJoin("Bob"); !errors.Is(err, ErrPlayerIDExhausted) {
			t.Fatalf("handleJoin Bob err = %v, want ErrPlayerIDExhausted", err)
		}
		if calls != MaxPlayerIDRetries {
			t.Fatalf("playerIDGen calls = %d, want %d", calls, MaxPlayerIDRetries)
		}
		if r.nextPublicID != beforePublicID {
			t.Fatalf("nextPublicID mutated on exhaustion: got %d, want %d", r.nextPublicID, beforePublicID)
		}
		if len(r.Players) != 1 {
			t.Fatalf("player count = %d, want 1", len(r.Players))
		}
	})

	t.Run("propagates generator error immediately", func(t *testing.T) {
		r := NewRoom("PID003", quiz)
		sentinel := errors.New("rng failure")
		var calls int
		r.playerIDGen = func() (string, error) {
			calls++
			return "", sentinel
		}
		if _, err := r.handleJoin("Alice"); !errors.Is(err, sentinel) {
			t.Fatalf("handleJoin err = %v, want %v", err, sentinel)
		}
		if calls != 1 {
			t.Fatalf("playerIDGen calls = %d, want 1", calls)
		}
		if len(r.Players) != 0 || r.nextPublicID != 0 {
			t.Fatalf("room mutated on generator error: players=%d nextPublicID=%d", len(r.Players), r.nextPublicID)
		}
	})

	t.Run("concurrent joins under forced pool collisions stay unique", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		r := NewRoom("PID004", quiz)
		pool := []string{"id-a", "id-b", "id-c", "id-d"}
		var cursor atomic.Int64
		r.playerIDGen = func() (string, error) {
			return pool[int(cursor.Add(1)-1)%len(pool)], nil
		}
		r.Start(ctx)
		defer r.Stop()

		var (
			mu        sync.Mutex
			ids       = make(map[string]struct{})
			exhausted atomic.Int32
			otherErrs atomic.Int32
			wg        sync.WaitGroup
		)
		for i := range 10 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				p, err := r.JoinPlayer(ctx, fmt.Sprintf("P%d", idx))
				if err != nil {
					if errors.Is(err, ErrPlayerIDExhausted) {
						exhausted.Add(1)
					} else {
						otherErrs.Add(1)
						t.Errorf("unexpected join err: %v", err)
					}
					return
				}
				mu.Lock()
				if _, dup := ids[p.ID]; dup {
					t.Errorf("duplicate player ID allocated: %q", p.ID)
				}
				ids[p.ID] = struct{}{}
				mu.Unlock()
			}(i)
		}
		wg.Wait()

		if otherErrs.Load() != 0 {
			t.Fatalf("unexpected join errors: %d", otherErrs.Load())
		}
		if len(ids) != len(pool) {
			t.Fatalf("unique players = %d, want %d", len(ids), len(pool))
		}
		if exhausted.Load() != int32(10-len(pool)) {
			t.Fatalf("exhausted = %d, want %d", exhausted.Load(), 10-len(pool))
		}
	})
}

func TestRoomRegisterConnReplacementAndCapBounds(t *testing.T) {
	quiz := newTestQuizSpec()

	t.Run("host re-register and replacement at MaxConnsPerHost does not evict sibling", func(t *testing.T) {
		r := NewRoom("REP001", quiz)
		hosts := make([]*ClientConn, MaxConnsPerHost)
		for i := range hosts {
			hosts[i] = &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
			r.handleRegister(hosts[i])
		}

		// Re-registering exact same ClientConn must not close any host.
		r.handleRegister(hosts[0])
		for i, h := range hosts {
			if h.closed.Load() {
				t.Fatalf("host[%d] closed on idempotent re-register", i)
			}
		}

		// Replacing hosts[0] with a new ClientConn sharing its *websocket.Conn must close only old hosts[0].
		replacement := &ClientConn{IsHost: true, Conn: hosts[0].Conn, SendCh: make(chan []byte, 16)}
		r.handleRegister(replacement)
		if !hosts[0].closed.Load() {
			t.Fatal("expected replaced hosts[0] to be closed")
		}
		for i := 1; i < len(hosts); i++ {
			if hosts[i].closed.Load() {
				t.Fatalf("unrelated host[%d] evicted during replacement", i)
			}
		}
		if replacement.closed.Load() {
			t.Fatal("replacement host should remain open")
		}
		if got := r.ConnectedCount(); got != MaxConnsPerHost {
			t.Fatalf("ConnectedCount = %d, want %d", got, MaxConnsPerHost)
		}
	})

	t.Run("player replacement at maxClients succeeds and invalid register does not displace live conn", func(t *testing.T) {
		r := NewRoom("REP002", quiz)
		r.SetMaxPlayers(1)
		p, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("handleJoin: %v", err)
		}
		sharedWS := new(websocket.Conn)
		orig := &ClientConn{ID: p.ID, Conn: sharedWS, SendCh: make(chan []byte, 16)}
		r.handleRegister(orig)

		// Fill room to maxClients.
		maxClients := r.maxPlayersLimit()*MaxConnsPerPlayer + MaxConnsPerHost
		for len(r.Clients) < maxClients {
			r.addClient(&ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)})
		}

		// Invalid unknown player sharing orig.Conn must be rejected without displacing orig.
		bogus := &ClientConn{ID: "nonexistent-id", Conn: sharedWS, SendCh: make(chan []byte, 8)}
		r.handleRegister(bogus)
		if !bogus.closed.Load() {
			t.Fatal("expected bogus conn closed")
		}
		if orig.closed.Load() || !r.Players[p.ID].Connected {
			t.Fatal("invalid registration displaced legitimate player conn")
		}

		// Valid replacement for Alice sharing orig.Conn succeeds even at maxClients.
		repl := &ClientConn{ID: p.ID, Conn: sharedWS, SendCh: make(chan []byte, 16)}
		r.handleRegister(repl)
		if !orig.closed.Load() || repl.closed.Load() {
			t.Fatalf("expected orig closed=%v repl closed=%v, want true/false", orig.closed.Load(), repl.closed.Load())
		}
		if !r.Players[p.ID].Connected || r.ConnectedCount() != maxClients {
			t.Fatalf("unexpected state after replacement: connected=%v count=%d want=%d", r.Players[p.ID].Connected, r.ConnectedCount(), maxClients)
		}
	})

	t.Run("replacing another player's conn marks old player disconnected and auto-reveals", func(t *testing.T) {
		r := NewRoom("REP003", quiz)
		timer := time.NewTimer(time.Hour)
		defer stopTimer(timer)
		r.activeTimer = timer

		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)

		p1, _ := r.handleJoin("Alice")
		p2, _ := r.handleJoin("Bob")
		sharedWS := new(websocket.Conn)
		c1 := &ClientConn{ID: p1.ID, Conn: sharedWS, SendCh: make(chan []byte, 16)}
		c2 := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		r.handleRegister(c1)
		r.handleRegister(c2)

		r.startQuestion(timer, false)
		// Bob answers; Alice has not answered.
		r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected QUESTION_ACTIVE while Alice connected, got %s", r.Phase)
		}

		// Host takes over the same *websocket.Conn pointer, disconnecting Alice.
		// Because all remaining connected players (Bob) answered, room must auto-reveal.
		hostReplace := &ClientConn{IsHost: true, Conn: sharedWS, SendCh: make(chan []byte, 32)}
		r.handleRegister(hostReplace)
		if !c1.closed.Load() {
			t.Fatal("expected displaced Alice conn closed")
		}
		if r.Players[p1.ID].Connected {
			t.Fatal("expected Alice marked disconnected after conn replacement")
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected auto-reveal after replacing last unanswered player conn, got %s", r.Phase)
		}

		// Verify host received LOBBY_UPDATE marking Alice offline.
		sawOffline := false
		for {
			select {
			case raw := <-host.SendCh:
				var msg LobbyUpdateMsg
				if json.Unmarshal(raw, &msg) == nil && msg.Type == "LOBBY_UPDATE" {
					for _, pl := range msg.Players {
						if pl.Name == "Alice" && !pl.Connected {
							sawOffline = true
						}
					}
				}
			default:
				goto done
			}
		}
	done:
		if !sawOffline {
			t.Fatal("expected LOBBY_UPDATE marking Alice disconnected")
		}
	})
}

func TestRoomConcurrentJoinLeaveAnswerAndTimerTeardownRace(t *testing.T) {
	// stopTimer(nil) must be a safe no-op.
	stopTimer(nil)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hub := NewHubWithMaxRooms(5*time.Minute, time.Hour, 10)
	defer hub.Close()

	room, err := hub.CreateRoom(newTestQuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 256)}
	if !room.Register(host) {
		t.Fatal("host register failed")
	}
	waitForMsgType(t, host.SendCh, "STATE_SYNC", time.Second)

	var drainWG sync.WaitGroup
	drain := func(ch <-chan []byte) {
		drainWG.Add(1)
		go func() {
			defer drainWG.Done()
			for range ch {
			}
		}()
	}
	drain(host.SendCh)

	const workers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			p, err := room.JoinPlayer(ctx, fmt.Sprintf("Race_%02d", idx))
			if err != nil {
				if !errors.Is(err, ErrRoomClosed) {
					t.Errorf("worker %d JoinPlayer: %v", idx, err)
				}
				return
			}
			c1 := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
			drain(c1.SendCh)
			if !room.Register(c1) {
				c1.closeSend()
				return
			}
			// Re-registering exact same conn and submitting answer concurrently with timer ops.
			room.Register(c1)
			room.SendInbound(InboundMsg{
				PlayerID:      p.ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        idx % 4,
			})
			if idx%4 == 0 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			}
			if idx%5 == 0 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			}
			room.Unregister(c1)
		}(i)
	}

	close(start)
	wg.Wait()

	// Tear down the room while timers and inbound messages may still be active.
	room.Stop()
	drainWG.Wait()

	if !isChannelClosed(room.Done()) {
		t.Fatal("expected room.Done() closed after Stop()")
	}
	if room.activeTimer != nil {
		t.Fatal("expected room.activeTimer cleared on shutdown")
	}
	if room.ConnectedCount() != 0 {
		t.Fatalf("expected ConnectedCount=0 after Stop(), got %d", room.ConnectedCount())
	}
}
