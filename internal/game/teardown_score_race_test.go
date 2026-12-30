package game

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestHubIdleTimeoutAndTeardownNoGoroutineLeak(t *testing.T) {
	// Allow any prior test teardown goroutines to settle before capturing baseline.
	runtime.GC()
	time.Sleep(15 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	quiz := newTestQuizSpec()

	// 1. Background gcLoop evicts both empty rooms (via emptyTTL) and connected timed rooms (via ttl).
	for cycle := 0; cycle < 3; cycle++ {
		hub := NewHubWithMaxRooms(35*time.Millisecond, 10*time.Millisecond, 20)

		// Empty rooms with no connected clients.
		emptyRooms := make([]*Room, 4)
		for i := range emptyRooms {
			r, err := hub.CreateRoom(quiz)
			if err != nil {
				t.Fatalf("cycle %d CreateRoom empty %d: %v", cycle, i, err)
			}
			emptyRooms[i] = r
		}

		// Active rooms with connected host/player and running (and paused) timers.
		activeRooms := make([]*Room, 4)
		activeConns := make([]*ClientConn, 0, 8)
		for i := range activeRooms {
			r, err := hub.CreateRoom(quiz)
			if err != nil {
				t.Fatalf("cycle %d CreateRoom active %d: %v", cycle, i, err)
			}
			activeRooms[i] = r
			host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
			if !r.Register(host) {
				t.Fatalf("cycle %d host register %d failed", cycle, i)
			}
			waitForMsgType(t, host.SendCh, "STATE_SYNC", time.Second)
			activeConns = append(activeConns, host)

			p, err := r.JoinPlayer(context.Background(), fmt.Sprintf("P%d", i))
			if err != nil {
				t.Fatalf("cycle %d JoinPlayer %d: %v", cycle, i, err)
			}
			pc := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
			if !r.Register(pc) {
				t.Fatalf("cycle %d player register %d failed", cycle, i)
			}
			waitForMsgType(t, pc.SendCh, "STATE_SYNC", time.Second)
			activeConns = append(activeConns, pc)

			// Start question timer; pause half of them to cover paused-timer teardown.
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
			if i%2 == 1 {
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			}
		}

		// Wait until gcLoop sweeps all expired rooms without explicit Close().
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			allGone := true
			for _, r := range emptyRooms {
				if !isChannelClosed(r.Done()) {
					allGone = false
					break
				}
			}
			for _, r := range activeRooms {
				if !isChannelClosed(r.Done()) {
					allGone = false
					break
				}
			}
			if allGone {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}

		for i, r := range append(emptyRooms, activeRooms...) {
			waitForRoomDone(t, r, 2*time.Second)
			if _, ok := hub.GetRoom(r.Code); ok {
				t.Fatalf("cycle %d room %d (%s) still present after idle timeout", cycle, i, r.Code)
			}
		}
		for i, c := range activeConns {
			if !c.closed.Load() {
				t.Fatalf("cycle %d conn %d not closed after idle sweep", cycle, i)
			}
		}

		hub.Close()
		if !isChannelClosed(hub.gcDone) {
			t.Fatalf("cycle %d gcDone not closed after Hub.Close", cycle)
		}
	}

	// 2. Explicit Hub.Close() tears down freshly created active rooms immediately.
	hub := NewHubWithMaxRooms(5*time.Minute, 25*time.Millisecond, 20)
	freshRooms := make([]*Room, 5)
	freshConns := make([]*ClientConn, 0, 5)
	for i := range freshRooms {
		r, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom fresh %d: %v", i, err)
		}
		freshRooms[i] = r
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		if !r.Register(host) {
			t.Fatalf("Register fresh host %d failed", i)
		}
		waitForMsgType(t, host.SendCh, "STATE_SYNC", time.Second)
		freshConns = append(freshConns, host)
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	}
	hub.Close()
	for i, r := range freshRooms {
		waitForRoomDone(t, r, 2*time.Second)
		if !freshConns[i].closed.Load() {
			t.Fatalf("fresh conn %d not closed after Hub.Close", i)
		}
	}

	// Confirm goroutine count returns to baseline + small tolerance.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+2 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("goroutine leak after room idle timeout and teardown: baseline=%d final=%d", baseline, runtime.NumGoroutine())
}

func TestRoomConcurrentScoreUpdatesAndSnapshotIsolationRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("SCRC01", newTestQuizSpec())
	room.Start(ctx)
	defer room.Stop()

	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 256)}
	if !room.Register(host) {
		t.Fatal("failed to register host")
	}
	waitForMsgType(t, host.SendCh, "STATE_SYNC", time.Second)

	const playerCount = 12
	players := make([]PlayerState, playerCount)
	internalIDs := make(map[string]struct{}, playerCount)
	conns := make([]*ClientConn, playerCount)
	var drainWG sync.WaitGroup

	for i := 0; i < playerCount; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("ScorePlayer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
		internalIDs[p.ID] = struct{}{}
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 128)}
		if !room.Register(c) {
			t.Fatalf("Register player %d failed", i)
		}
		conns[i] = c
		drainWG.Add(1)
		go func(ch <-chan []byte) {
			defer drainWG.Done()
			for range ch {
			}
		}(c.SendCh)
	}
	drainWG.Add(1)
	go func(ch <-chan []byte) {
		defer drainWG.Done()
		for range ch {
		}
	}(host.SendCh)

	// Start concurrent snapshot readers that actively inspect (and mutate cloned) Answers maps
	// while the room actor processes answers, overrides, merges, and reopens.
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup
	var snapshotErrs atomic.Int32

	for rIdx := 0; rIdx < 4; rIdx++ {
		readerWG.Add(1)
		go func(worker int) {
			defer readerWG.Done()
			for {
				select {
				case <-stopReaders:
					return
				default:
				}
				standings, err := room.Standings(ctx)
				if err != nil {
					if !errors.Is(err, ErrRoomClosed) && !errors.Is(err, context.Canceled) {
						snapshotErrs.Add(1)
						t.Errorf("Standings error: %v", err)
					}
					return
				}
				for _, st := range standings {
					if _, leaked := internalIDs[st.ID]; leaked {
						snapshotErrs.Add(1)
						t.Errorf("Standings leaked internal ID %q", st.ID)
					}
					if st.Answers != nil {
						snapshotErrs.Add(1)
						t.Errorf("Standings exposed non-nil Answers map for %q", st.Name)
					}
				}
				if worker%2 == 0 {
					p := players[worker%2]
					if ps, ok, err := room.PlayerSession(ctx, p.ID); err == nil && ok {
						// Reading and mutating the returned snapshot map must never race with the actor.
						_ = len(ps.Answers)
						for qIdx, ans := range ps.Answers {
							_ = qIdx
							_ = ans.Points
						}
						if ps.Answers != nil {
							ps.Answers[999] = RoundAnswer{Correct: true, Points: 99999}
						}
					}
				} else {
					// Reclaim an unmerged player (players[0] or players[2]) so we don't re-create
					// the merge source player in an unlocked room.
					p := players[(worker%2)*2]
					if jp, _, err := room.JoinOrReclaimPlayer(ctx, p.Name, p.ID); err == nil {
						_ = len(jp.Answers)
						if jp.Answers != nil {
							jp.Answers[998] = RoundAnswer{Correct: false, Points: -1}
						}
					}
				}
			}
		}(rIdx)
	}

	// Q0: MCQ (correct choice is 1). Even players answer right, odd players answer wrong.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := room.QuestionSnapshot(ctx, 0)
		if err == nil && snap.Status == QuestionActive {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var ansWG sync.WaitGroup
	for i := 0; i < playerCount; i++ {
		ansWG.Add(1)
		go func(idx int) {
			defer ansWG.Done()
			choice := 1
			if idx%2 == 1 {
				choice = 0
			}
			room.SendInbound(InboundMsg{
				PlayerID:      players[idx].ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        choice,
			})
		}(i)
	}
	ansWG.Wait()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := room.QuestionSnapshot(ctx, 0)
		if err == nil && snap.Revealed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Concurrently toggle HOST_OVERRIDE_ANSWER for player 1 twice (true -> false) and settle to true.
	overrideTrue := true
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: players[1].ID, Correct: &overrideTrue})

	// Advance to leaderboard -> Q1 (text: "Paris") -> reveal.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) // LEADERBOARD
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) // Q1 active
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := room.QuestionSnapshot(ctx, 1)
		if err == nil && snap.Status == QuestionActive {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < playerCount; i++ {
		ansWG.Add(1)
		go func(idx int) {
			defer ansWG.Done()
			text := "Paris"
			if idx == 3 {
				text = "Lyon"
			}
			room.SendInbound(InboundMsg{
				PlayerID:      players[idx].ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 1,
				Text:          text,
			})
		}(i)
	}
	ansWG.Wait()

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := room.QuestionSnapshot(ctx, 1)
		if err == nil && snap.Revealed {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Merge player 3 (wrong on Q1, wrong on Q0) into player 1 (overridden right on Q0, right on Q1).
	room.SendInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: players[3].ID,
		TargetPlayerID: players[1].ID,
	})

	// Stop snapshot readers before asserting final deterministic state.
	close(stopReaders)
	readerWG.Wait()

	if snapshotErrs.Load() > 0 {
		t.Fatalf("encountered %d snapshot isolation errors", snapshotErrs.Load())
	}

	// Wait for merge to settle deterministically before asserting final standings.
	var finalStandings []PlayerState
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var err error
		finalStandings, err = room.Standings(ctx)
		if err != nil {
			t.Fatalf("final Standings: %v", err)
		}
		if len(finalStandings) == playerCount-1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(finalStandings) != playerCount-1 {
		t.Fatalf("final player count = %d, want %d (after merge)", len(finalStandings), playerCount-1)
	}

	byName := make(map[string]PlayerState, len(finalStandings))
	for _, st := range finalStandings {
		byName[st.Name] = st
	}
	// Player 0: Q0 right (1000) + Q1 right (1000 + 100 streak) = 2100, streak 2.
	p0 := byName[players[0].Name]
	if p0.Score != 2100 || p0.Streak != 2 {
		t.Fatalf("player 0 score/streak = (%d, %d), want (2100, 2)", p0.Score, p0.Streak)
	}
	// Player 1: Q0 overridden right (1000) + Q1 right (1000 + 100 streak) = 2100, streak 2.
	p1 := byName[players[1].Name]
	if p1.Score != 2100 || p1.Streak != 2 {
		t.Fatalf("player 1 score/streak = (%d, %d), want (2100, 2)", p1.Score, p1.Streak)
	}
	// Player 5: Q0 wrong (0) + Q1 right (1000) = 1000, streak 1.
	p5 := byName[players[5].Name]
	if p5.Score != 1000 || p5.Streak != 1 {
		t.Fatalf("player 5 score/streak = (%d, %d), want (1000, 1)", p5.Score, p5.Streak)
	}
	// Player 3 must have been removed by merge.
	if _, exists := byName[players[3].Name]; exists {
		t.Fatalf("merged source player %q still present in standings", players[3].Name)
	}

	// Ensure mutated snapshot maps never leaked sentinel question IDs into room state.
	ps, ok, err := room.PlayerSession(ctx, players[0].ID)
	if err != nil || !ok {
		t.Fatalf("PlayerSession p0: ok=%v err=%v", ok, err)
	}
	if _, tainted := ps.Answers[999]; tainted {
		t.Fatal("mutating cloned PlayerSession.Answers leaked into actor state")
	}
	if _, tainted := ps.Answers[998]; tainted {
		t.Fatal("mutating cloned JoinOrReclaimPlayer.Answers leaked into actor state")
	}

	room.Stop()
	drainWG.Wait()
}

func TestRoomTeardownCancelsBlockedRPCsAndTimerCleanly(t *testing.T) {
	room := NewRoom("STOP01", newTestQuizSpec())
	room.Start(context.Background())

	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	if !room.Register(host) {
		t.Fatal("failed to register host")
	}
	waitForMsgType(t, host.SendCh, "STATE_SYNC", time.Second)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	const workers = 24
	var wg sync.WaitGroup
	var unexpectedErrs atomic.Int32
	start := make(chan struct{})
	ctx := context.Background()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			var err error
			switch idx % 6 {
			case 0:
				_, err = room.JoinPlayer(ctx, fmt.Sprintf("Late_%d", idx))
			case 1:
				_, err = room.Info(ctx)
			case 2:
				_, err = room.Standings(ctx)
			case 3:
				_, _, err = room.PlayerSession(ctx, "missing")
			case 4:
				_, err = room.QuestionSnapshot(ctx, 0)
			case 5:
				b := true
				err = room.ConfigureRoom(ctx, &b, nil, "")
			}
			if err != nil && !errors.Is(err, ErrRoomClosed) {
				unexpectedErrs.Add(1)
				t.Errorf("worker %d unexpected err: %v", idx, err)
			}
		}(i)
	}

	close(start)
	room.Stop()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RPC callers hung after room.Stop()")
	}
	if !isChannelClosed(room.Done()) {
		t.Fatal("expected room.Done() to be closed")
	}
	if !host.closed.Load() {
		t.Fatal("expected host client closed on room.Stop()")
	}
	if unexpectedErrs.Load() > 0 {
		t.Fatalf("saw %d unexpected RPC errors during teardown", unexpectedErrs.Load())
	}
}
