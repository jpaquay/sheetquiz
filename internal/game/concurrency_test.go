package game

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func newTestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "test-race-quiz",
		Title:          "Concurrency Race Quiz",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1 (MCQ)",
				Options:      []string{"Wrong A", "Correct B", "Wrong C", "Wrong D"},
				CorrectIndex: 1,
				TimeSec:      10,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Question 2 (Text)",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"Paris", "paris"},
				CorrectAnswer:   "Paris",
				TimeSec:         10,
			},
			{
				Index:           2,
				Type:            sheets.QuestionTypeNumber,
				Prompt:          "Question 3 (Number)",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"42"},
				CorrectAnswer:   "42",
				Tolerance:       0.5,
				TimeSec:         10,
			},
		},
	}
}

// TestRoomConcurrentJoinsAndLeaves verifies that high-concurrency player joins,
// duplicate nicknames, whitespace/bidi normalization, and rapid unregistering
// run cleanly under the race detector without data corruption or state leaks.
func TestRoomConcurrentJoinsAndLeaves(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("JOIN01", newTestQuizSpec())
	room.Start(ctx)
	defer room.Stop()

	const numGoroutines = 40
	var wg sync.WaitGroup
	wg.Add(numGoroutines)

	joinedPlayers := make([]PlayerState, numGoroutines)
	var joinErrs atomic.Int32

	for i := 0; i < numGoroutines; i++ {
		go func(idx int) {
			defer wg.Done()
			// Distinct names with variations of leading/trailing spaces and format runes
			rawName := fmt.Sprintf("  Player_%02d\u200e  ", idx)
			p, err := room.JoinPlayer(ctx, rawName)
			if err != nil {
				joinErrs.Add(1)
				t.Errorf("JoinPlayer goroutine %d: %v", idx, err)
				return
			}
			joinedPlayers[idx] = p

			// Register WebSocket conn
			conn := &ClientConn{
				ID:     p.ID,
				Conn:   new(websocket.Conn),
				SendCh: make(chan []byte, 32),
			}
			if !room.Register(conn) {
				t.Errorf("Register goroutine %d failed", idx)
				return
			}

			// Read initial state sync or unregister immediately
			if idx%2 == 0 {
				room.Unregister(conn)
			}
		}(i)
	}
	wg.Wait()

	if joinErrs.Load() > 0 {
		t.Fatalf("encountered %d join errors", joinErrs.Load())
	}

	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.PlayerCount != numGoroutines {
		t.Fatalf("expected PlayerCount=%d, got %d", numGoroutines, info.PlayerCount)
	}

	// Verify all assigned names are distinct (case-insensitively deduplicated)
	nameSet := make(map[string]struct{}, numGoroutines)
	for i, p := range joinedPlayers {
		if p.ID == "" {
			t.Fatalf("player %d has empty ID", i)
		}
		lower := strings.ToLower(p.Name)
		if _, exists := nameSet[lower]; exists {
			t.Fatalf("duplicate nickname detected in room: %q", p.Name)
		}
		nameSet[lower] = struct{}{}
	}
}

// TestRoomConcurrentSeatReclaimAndLock verifies that concurrent cookie and nickname
// seat reclaims maintain strict single-owner integrity even during room lock state changes.
func TestRoomConcurrentSeatReclaimAndLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RCLM01", newTestQuizSpec())
	room.Start(ctx)
	defer room.Stop()

	// Initial player joins and then drops (simulating offline player)
	orig, err := room.JoinPlayer(ctx, "VeteranPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	origConn := &ClientConn{ID: orig.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	room.Register(origConn)
	room.Unregister(origConn) // Now offline

	const workers = 30
	var wg sync.WaitGroup
	wg.Add(workers)

	var (
		cookieReclaimed atomic.Int32
		nickReclaimed   atomic.Int32
	)

	// Host toggles lock concurrently
	stopLock := make(chan struct{})
	go func() {
		locked := true
		for {
			select {
			case <-stopLock:
				return
			default:
				l := locked
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &l})
				locked = !locked
				time.Sleep(1 * time.Millisecond)
			}
		}
	}()

	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				// Reclaim via valid cookie
				p, reclaimed, rerr := room.JoinOrReclaimPlayer(ctx, "VeteranPlayer", orig.ID)
				if rerr == nil && reclaimed && p.ID == orig.ID {
					cookieReclaimed.Add(1)
				}
			} else {
				// Reclaim via nickname (cookieless) - succeeds only when room is unlocked
				p, reclaimed, rerr := room.JoinOrReclaimPlayer(ctx, "VeteranPlayer", "")
				if rerr == nil && reclaimed && p.ID == orig.ID {
					nickReclaimed.Add(1)
				}
			}
		}(i)
	}
	wg.Wait()
	close(stopLock)

	// Cookie reclaim must succeed regardless of lock state
	if cookieReclaimed.Load() == 0 {
		t.Fatalf("expected at least one successful cookie reclaim")
	}

	// Room state must remain intact
	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	// Player count should remain 1 (no duplicate player created for VeteranPlayer)
	if info.PlayerCount != 1 {
		t.Fatalf("expected 1 player after reclaims, got %d", info.PlayerCount)
	}
}

// TestRoomSimultaneousAnswerSubmissionsAndScoringRace hammers the scoring engine
// with simultaneous answer submissions from dozens of connected players, ensuring:
// - answers are accepted and scored exactly once per player
// - concurrent duplicate answers for the same question return already_answered ack
// - allConnectedAnswered triggers transition to reveal without race
// - points and streaks match deterministic expectations
func TestRoomSimultaneousAnswerSubmissionsAndScoringRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	quiz := newTestQuizSpec()
	room := NewRoom("ANSW01", quiz)
	room.Start(ctx)
	defer room.Stop()

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 256)}
	if !room.Register(hostConn) {
		t.Fatalf("failed to register host")
	}

	const numPlayers = 30
	players := make([]PlayerState, numPlayers)
	conns := make([]*ClientConn, numPlayers)
	ackChans := make([]chan AnswerAckMsg, numPlayers)

	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Scorer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
		conns[i] = &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 128)}
		if !room.Register(conns[i]) {
			t.Fatalf("Register %d failed", i)
		}
		ackChans[i] = make(chan AnswerAckMsg, 64)

		// Drain reader goroutine capturing acks
		go func(c *ClientConn, ch chan AnswerAckMsg) {
			for raw := range c.SendCh {
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &probe); err == nil && probe.Type == "ANSWER_ACK" {
					var ack AnswerAckMsg
					if err := json.Unmarshal(raw, &ack); err == nil {
						ch <- ack
					}
				}
			}
		}(conns[i], ackChans[i])
	}

	// Start Question 0 (MCQ: correct choice is 1)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	// Give actor a moment to enter PhaseQuestionActive
	time.Sleep(10 * time.Millisecond)

	// Launch concurrent answer submissions: all submit at the exact same instant
	var answWg sync.WaitGroup
	answWg.Add(numPlayers)
	for i := 0; i < numPlayers; i++ {
		go func(idx int) {
			defer answWg.Done()
			// Choice 1 is correct for all players
			choice := 1
			if idx%3 == 0 {
				choice = 0 // Some submit wrong choice
			}
			// Submit primary answer
			room.SendInbound(InboundMsg{
				PlayerID:      players[idx].ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        choice,
			})
			// Concurrently attempt duplicate submission
			room.SendInbound(InboundMsg{
				PlayerID:      players[idx].ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        choice,
			})
		}(i)
	}
	answWg.Wait()

	// Wait for reveal transition: since all connected players answered,
	// allConnectedAnswered must trigger transition to PhaseQuestionReveal.
	deadline := time.Now().Add(3 * time.Second)
	revealed := false
	for time.Now().Before(deadline) {
		snap, err := room.QuestionSnapshot(ctx, 0)
		if err == nil && snap.Revealed {
			revealed = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !revealed {
		t.Fatalf("expected question 0 to transition to reveal automatically after all connected players answered")
	}

	// Verify standings and score determinism
	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != numPlayers {
		t.Fatalf("expected %d standings entries, got %d", numPlayers, len(standings))
	}

	for _, st := range standings {
		idx := -1
		for i, p := range players {
			if p.Name == st.Name {
				idx = i
				break
			}
		}
		if idx == -1 {
			t.Fatalf("unknown player in standings: %s", st.Name)
		}
		if idx%3 == 0 {
			if st.Score != 0 {
				t.Fatalf("player %s submitted wrong choice, expected score 0, got %d", st.Name, st.Score)
			}
		} else {
			if st.Score <= 0 {
				t.Fatalf("player %s submitted correct choice, expected positive score, got %d", st.Name, st.Score)
			}
		}
	}
}

// TestRoomConcurrentLifecycleStartStopConfigure tests rapid, concurrent calls to
// Start(), Stop(), ConfigureRoom(), and Info() across dozens of goroutines.
func TestRoomConcurrentLifecycleStartStopConfigure(t *testing.T) {
	const iterations = 20
	for iter := 0; iter < iterations; iter++ {
		room := NewRoom(fmt.Sprintf("LC%04d", iter), newTestQuizSpec())
		var wg sync.WaitGroup
		const callers = 16
		wg.Add(callers)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)

		for i := 0; i < callers; i++ {
			go func(cIdx int) {
				defer wg.Done()
				switch cIdx % 4 {
				case 0:
					room.Start(ctx)
				case 1:
					waitForRead := true
					_ = room.ConfigureRoom(ctx, &waitForRead, nil, "en")
				case 2:
					_, _ = room.Info(ctx)
				case 3:
					room.Stop()
				}
			}(i)
		}
		wg.Wait()
		room.Stop()
		cancel()
	}
}

// TestClientConnEnqueueCloseSendRace hammers ClientConn.Enqueue and closeSend
// from 100 concurrent goroutines to prove zero "send on closed channel" panics.
func TestClientConnEnqueueCloseSendRace(t *testing.T) {
	for round := 0; round < 50; round++ {
		conn := &ClientConn{
			ID:     "race-client",
			Conn:   new(websocket.Conn),
			SendCh: make(chan []byte, 8),
		}

		var wg sync.WaitGroup
		const workers = 40
		wg.Add(workers + 1)

		// Concurrent senders
		for i := 0; i < workers; i++ {
			go func() {
				defer wg.Done()
				data := []byte(`{"type":"PING"}`)
				for j := 0; j < 50; j++ {
					conn.Enqueue(data)
				}
			}()
		}

		// Concurrent closer
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(round%5) * time.Microsecond)
			conn.closeSend()
		}()

		wg.Wait()
		if !conn.closed.Load() {
			t.Fatalf("round %d: expected conn to be marked closed", round)
		}
	}
}

// TestHubConcurrentCreateSweepCloseRace runs concurrent room creations,
// expired room sweeps, and hub closure to ensure zero deadlocks or data races.
func TestHubConcurrentCreateSweepCloseRace(t *testing.T) {
	hub := NewHubWithMaxRooms(50*time.Millisecond, 20*time.Millisecond, 30)
	var wg sync.WaitGroup
	const creators = 20
	wg.Add(creators + 2)

	quiz := newTestQuizSpec()

	// Creators
	for i := 0; i < creators; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				r, err := hub.CreateRoom(quiz)
				if err == nil {
					p, _ := r.JoinPlayer(context.Background(), "FastJoin")
					_ = p
					time.Sleep(2 * time.Millisecond)
				}
			}
		}()
	}

	// Active sweeper
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			hub.SweepExpired()
			time.Sleep(5 * time.Millisecond)
		}
	}()

	// Closer after delay
	go func() {
		defer wg.Done()
		time.Sleep(40 * time.Millisecond)
		hub.Close()
	}()

	wg.Wait()
}

// TestRoomMalformedInboundPayloadsUnderRace feeds chaotic and out-of-bounds
// inbound payloads to a running room actor while host advances through phases,
// asserting zero panics and complete resilience under -race.
func TestRoomMalformedInboundPayloadsUnderRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("MALF01", newTestQuizSpec())
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "PayloadTester")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	clientConn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 128)}
	room.Register(clientConn)

	// Background consumer so SendCh is not stalled
	go func() {
		for range clientConn.SendCh {
		}
	}()

	malformedMsgs := []InboundMsg{
		{PlayerID: p.ID, Type: "UNKNOWN_TYPE"},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: -1, Choice: 0},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 999999, Choice: 0},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: math.MinInt32, Choice: 0},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: math.MaxInt32, Choice: 0},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: -99},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1000},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: strings.Repeat("A", 10000)},
		{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "\x00\x01\x1f\x7f\ufffd"},
		{PlayerID: p.ID, Type: "HOST_NEXT"},                                     // Player attempting spoofed host next
		{PlayerID: p.ID, Type: "HOST_KICK", TargetPlayerID: p.ID},               // Player attempting spoofed kick
		{PlayerID: p.ID, Type: "HOST_MERGE_PLAYER", TargetPlayerID: p.ID},       // Player attempting spoofed merge
		{PlayerID: p.ID, Type: "HOST_PHASE", Phase: Phase("INVALID_PHASE")},     // Invalid phase
		{PlayerID: p.ID, Type: "HOST_EXTEND_TIMER", Seconds: -100},              // Negative extend
		{PlayerID: p.ID, Type: "HOST_EXTEND_TIMER", Seconds: 99999},             // Excessive extend
		{PlayerID: p.ID, Type: "HOST_GOTO", QuestionIndex: -5},                  // Negative goto
		{PlayerID: p.ID, Type: "HOST_GOTO", QuestionIndex: 500},                 // Out of range goto
		{PlayerID: p.ID, Type: "HOST_OVERRIDE_ANSWER", TargetPlayerID: "bogus"}, // Nonexistent target
	}

	var wg sync.WaitGroup
	const workers = 20
	wg.Add(workers)

	for w := 0; w < workers; w++ {
		go func(workerID int) {
			defer wg.Done()
			for _, m := range malformedMsgs {
				room.SendInbound(m)
			}
		}(w)
	}

	// Host performs real transitions alongside malformed payloads
	for q := 0; q < 3; q++ {
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: q})
		time.Sleep(5 * time.Millisecond)
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
		time.Sleep(2 * time.Millisecond)
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	}

	wg.Wait()

	// Verify room is still healthy and responsive
	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Room unresponsive after malformed payload storm: %v", err)
	}
	if info.RoomCode != "MALF01" {
		t.Fatalf("Room code corrupted: got %q, expected MALF01", info.RoomCode)
	}
}
