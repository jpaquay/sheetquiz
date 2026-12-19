package game

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestCalculateScore(t *testing.T) {
	if got := CalculateScore("standard", 18*time.Second, 20*time.Second, 1); got != 1000 {
		t.Fatalf("standard streak 1 = %d, want 1000", got)
	}
	if got := CalculateScore("speed", 0, 20*time.Second, 1); got != 1000 {
		t.Fatalf("speed instant = %d, want 1000", got)
	}
	if got := CalculateScore("speed", 20*time.Second, 20*time.Second, 1); got != 500 {
		t.Fatalf("speed at deadline = %d, want 500", got)
	}
	// Streak bonus caps at +500 (streak 6 => +500; streak 8 => still +500).
	if got := CalculateScore("standard", 0, 20*time.Second, 8); got != 1500 {
		t.Fatalf("standard streak 8 = %d, want 1500", got)
	}
}

func TestRoomFSMAndSanitization(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "test",
		Title:          "FSM Test",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Prompt:       "Q1",
				Options:      []string{"A", "B", "C", "D"},
				CorrectIndex: 2,
				TimeSec:      15,
			},
			{
				Index:        1,
				Prompt:       "Q2",
				Options:      []string{"True", "False"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}

	ctx := context.Background()
	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	p1, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer 1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "alice")
	if err != nil {
		t.Fatalf("JoinPlayer 2: %v", err)
	}
	if p2.Name != "alice #2" {
		t.Fatalf("expected deduplicated name 'alice #2', got %q", p2.Name)
	}

	// Dummy websocket pointers as map keys (room only writes to SendCh).
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}

	room.RegisterCh <- hostConn
	room.RegisterCh <- p1Conn
	room.RegisterCh <- p2Conn

	drainSync := func(ch chan []byte, wantPhase Phase) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &probe); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if probe.Type == "STATE_SYNC" {
					var sync StateSyncMsg
					if err := json.Unmarshal(raw, &sync); err != nil {
						t.Fatalf("unmarshal sync: %v", err)
					}
					if sync.Phase == wantPhase {
						return sync
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for STATE_SYNC phase %s", wantPhase)
			}
		}
	}

	drainSync(p1Conn.SendCh, PhaseLobby)

	// Host advances to QUESTION_ACTIVE (Q0).
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	active := drainSync(p1Conn.SendCh, PhaseQuestionActive)
	if active.Question == nil || active.Question.CorrectIndex != nil {
		t.Fatalf("correct_index MUST be nil during QUESTION_ACTIVE, got %+v", active.Question)
	}

	// Player 1 submits correct choice (2), Player 2 submits wrong choice (0).
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 2}
	// Duplicate submission must be ignored.
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}
	room.InboundCh <- InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}

	// Because all connected players answered, room must auto-transition to QUESTION_REVEAL.
	reveal := drainSync(p1Conn.SendCh, PhaseQuestionReveal)
	if reveal.Question == nil || reveal.Question.CorrectIndex == nil || *reveal.Question.CorrectIndex != 2 {
		t.Fatalf("expected correct_index=2 in reveal, got %+v", reveal.Question)
	}
	if reveal.Self == nil || reveal.Self.Score != 1000 || reveal.Self.Streak != 1 {
		t.Fatalf("unexpected p1 self view: %+v", reveal.Self)
	}

	// Simulate p1 reconnect mid-reveal.
	room.UnregisterCh <- p1Conn
	p1Reconn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	room.RegisterCh <- p1Reconn
	reconnSync := drainSync(p1Reconn.SendCh, PhaseQuestionReveal)
	if reconnSync.Self == nil || reconnSync.Self.Score != 1000 {
		t.Fatalf("reconnect lost score: %+v", reconnSync.Self)
	}

	// Advance: REVEAL -> LEADERBOARD -> QUESTION_ACTIVE (Q1) -> REVEAL -> LEADERBOARD -> PODIUM.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhaseLeaderboard)

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	q2Active := drainSync(p1Reconn.SendCh, PhaseQuestionActive)
	if q2Active.Question == nil || q2Active.Question.Index != 1 || q2Active.Question.CorrectIndex != nil {
		t.Fatalf("unexpected Q2 active state: %+v", q2Active.Question)
	}

	// Host skips timer to reveal Q2.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhaseQuestionReveal)

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhaseLeaderboard)

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhasePodium)

	// Joining after PODIUM must fail.
	if _, err := room.JoinPlayer(ctx, "Latecomer"); err != ErrRoomEnded {
		t.Fatalf("expected ErrRoomEnded, got %v", err)
	}
}

func TestHubTTLSweep(t *testing.T) {
	hub := NewHub(20*time.Millisecond, time.Hour)
	defer hub.Close()

	r, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	time.Sleep(35 * time.Millisecond)

	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("swept = %d, want 1", swept)
	}
	if _, ok := hub.GetRoom(r.Code); ok {
		t.Fatal("expected expired room to be removed")
	}
}

func TestOpenEndedTextAndNumericTolerance(t *testing.T) {
	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"450"},
		Tolerance:       50,
	}
	if !IsOpenAnswerCorrect(numQ, "400") || !IsOpenAnswerCorrect(numQ, "500") || !IsOpenAnswerCorrect(numQ, " 475 ") {
		t.Fatal("expected numeric guesses within ±50 to pass")
	}
	if IsOpenAnswerCorrect(numQ, "399") || IsOpenAnswerCorrect(numQ, "abc") {
		t.Fatal("expected out-of-range or non-numeric guesses to fail")
	}

	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Café", "Thé Vert"},
	}
	if !IsOpenAnswerCorrect(textQ, "cafe") || !IsOpenAnswerCorrect(textQ, "CAFÉ!") {
		t.Fatal("expected accent/case-insensitive text match to pass")
	}
	if IsOpenAnswerCorrect(textQ, "Espresso") {
		t.Fatal("expected wrong text answer to fail")
	}
}

func TestNonLinearNavigationReopenAndScoringPreservation(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "nav-test",
		Title:          "Navigation Test",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 20},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p1, err := room.JoinPlayer(ctx, "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.RegisterCh <- hostConn
	room.RegisterCh <- p1Conn

	drainSync := func(ch chan []byte, wantPhase Phase, wantIdx int) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &probe); err != nil {
					t.Fatalf("unmarshal: %v", err)
				}
				if probe.Type != "STATE_SYNC" {
					continue
				}
				var sync StateSyncMsg
				if err := json.Unmarshal(raw, &sync); err != nil {
					t.Fatalf("unmarshal sync: %v", err)
				}
				if sync.Phase == wantPhase && (wantIdx < 0 || sync.QuestionIndex == wantIdx) {
					return sync
				}
			case <-deadline:
				t.Fatalf("timed out waiting for STATE_SYNC phase=%s idx=%d", wantPhase, wantIdx)
			}
		}
	}

	hostLobby := drainSync(hostConn.SendCh, PhaseLobby, 0)
	if len(hostLobby.Questions) != 3 {
		t.Fatalf("host lobby Questions len = %d, want 3", len(hostLobby.Questions))
	}
	p1Lobby := drainSync(p1Conn.SendCh, PhaseLobby, 0)
	if len(p1Lobby.Questions) != 0 {
		t.Fatalf("player MUST NOT receive Questions nav list, got %d", len(p1Lobby.Questions))
	}

	// Non-host attempt to jump must be ignored.
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, IsHost: false, Type: "HOST_GOTO", QuestionIndex: 2}

	// Play Q0 -> reveal (p1 gets 1000 pts, streak 1).
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}
	drainSync(p1Conn.SendCh, PhaseQuestionActive, 0)
	// Snapshot before reveal must hide correct index.
	snapUnrevealed, err := room.QuestionSnapshot(ctx, 0)
	if err != nil || snapUnrevealed.Revealed || snapUnrevealed.CorrectIndex != -1 || snapUnrevealed.CorrectAnswer != "" {
		t.Fatalf("unrevealed snapshot leaked answer: %+v err=%v", snapUnrevealed, err)
	}
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}
	drainSync(p1Conn.SendCh, PhaseQuestionReveal, 0)

	// Jump straight to Q2 -> answer correctly (1000 + 100 streak = 1100, total 2100).
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2}
	drainSync(p1Conn.SendCh, PhaseQuestionActive, 2)
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Choice: 0}
	q2Reveal := drainSync(p1Conn.SendCh, PhaseQuestionReveal, 2)
	if q2Reveal.Self == nil || q2Reveal.Self.Score != 2100 || q2Reveal.Self.Streak != 2 {
		t.Fatalf("expected score=2100 streak=2 after Q0+Q2, got %+v", q2Reveal.Self)
	}

	// Revisit Q0 via HOST_GOTO -> opens directly in QUESTION_REVEAL without wiping scores.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}
	revisitQ0 := drainSync(p1Conn.SendCh, PhaseQuestionReveal, 0)
	if revisitQ0.Self == nil || revisitQ0.Self.Score != 2100 || revisitQ0.Self.LastDelta != 1000 {
		t.Fatalf("revisit Q0 corrupted score/delta: %+v", revisitQ0.Self)
	}
	if len(revisitQ0.Counts) != 2 || revisitQ0.Counts[0] != 1 {
		t.Fatalf("expected Q0 counts [1,0], got %+v", revisitQ0.Counts)
	}
	snapRevealed, err := room.QuestionSnapshot(ctx, 0)
	if err != nil || !snapRevealed.Revealed || snapRevealed.CorrectIndex != 0 || snapRevealed.CorrectAnswer != "A" {
		t.Fatalf("unexpected revealed snapshot: %+v err=%v", snapRevealed, err)
	}

	// HOST_NEXT from Q0 reveal -> Leaderboard -> HOST_NEXT smart-jumps to remaining unplayed Q1!
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhaseLeaderboard, 0)
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	q1Active := drainSync(p1Conn.SendCh, PhaseQuestionActive, 1)
	if q1Active.Self == nil || q1Active.Self.Score != 2100 {
		t.Fatalf("score before Q1 = %+v, want 2100", q1Active.Self)
	}
	room.InboundCh <- InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}
	q1Reveal := drainSync(p1Conn.SendCh, PhaseQuestionReveal, 1)
	if q1Reveal.Self == nil || q1Reveal.Self.Score != 3300 {
		t.Fatalf("expected score=3300 after Q1 (1200 pts), got %+v", q1Reveal.Self)
	}

	// Reopen Q0 explicitly -> clears only Q0 points (1000), preserves Q2+Q1 (2300).
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}
	q0Reopen := drainSync(p1Conn.SendCh, PhaseQuestionActive, 0)
	if q0Reopen.Self == nil || q0Reopen.Self.Score != 2300 || q0Reopen.Self.HasAnswered {
		t.Fatalf("expected score=2300 and HasAnswered=false after reopen Q0, got %+v", q0Reopen.Self)
	}

	// Host switches back to LOBBY so latecomer can join while scores remain intact.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}
	drainSync(hostConn.SendCh, PhaseLobby, 0)
	if _, err := room.JoinPlayer(ctx, "LateFriend"); err != nil {
		t.Fatalf("expected latecomer join in LOBBY to succeed, got %v", err)
	}
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard}
	lb := drainSync(hostConn.SendCh, PhaseLeaderboard, 0)
	if len(lb.Leaderboard) != 2 || lb.Leaderboard[0].Score != 2300 {
		t.Fatalf("unexpected leaderboard after late join: %+v", lb.Leaderboard)
	}

	// Resume from LOBBY via HOST_NEXT after Q0 is already revealed -> jumps to next unrevealed Q1/Q2 (here Q0 was reopened so Q0 is active/unrevealed, wait: Q1 and Q2 are revealed, Q0 is unrevealed).
	// Re-reveal Q0, then go to LOBBY, reopen Q2? No, simply reveal Q0 so Q1 & Q2 are revealed, then reopen Q2, go to LOBBY, HOST_NEXT -> jumps to Q2.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}
	drainSync(hostConn.SendCh, PhaseQuestionActive, 0)
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	drainSync(hostConn.SendCh, PhaseQuestionReveal, 0)

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 2}
	drainSync(hostConn.SendCh, PhaseQuestionActive, 2)
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}
	drainSync(hostConn.SendCh, PhaseLobby, 2)
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	resumed := drainSync(hostConn.SendCh, PhaseQuestionActive, 2)
	if resumed.Question == nil || resumed.Question.Index != 2 {
		t.Fatalf("expected HOST_NEXT from LOBBY to resume unrevealed Q2, got %+v", resumed.Question)
	}
}

func TestHubMaxRoomsAndRoomMaxPlayers(t *testing.T) {
	hub := NewHubWithMaxRooms(20*time.Millisecond, time.Hour, 2)
	defer hub.Close()

	if _, err := hub.CreateRoom(sheets.DemoQuiz()); err != nil {
		t.Fatalf("CreateRoom 1: %v", err)
	}
	if _, err := hub.CreateRoom(sheets.DemoQuiz()); err != nil {
		t.Fatalf("CreateRoom 2: %v", err)
	}
	if _, err := hub.CreateRoom(sheets.DemoQuiz()); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom 3 err = %v, want ErrTooManyRooms", err)
	}

	// Once TTL passes, CreateRoom sweeps expired rooms automatically.
	time.Sleep(35 * time.Millisecond)
	r3, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom after TTL expiry: %v", err)
	}

	r3.SetMaxPlayers(2)
	ctx := context.Background()
	if _, err := r3.JoinPlayer(ctx, "P1"); err != nil {
		t.Fatalf("JoinPlayer 1: %v", err)
	}
	if _, err := r3.JoinPlayer(ctx, "P2"); err != nil {
		t.Fatalf("JoinPlayer 2: %v", err)
	}
	if _, err := r3.JoinPlayer(ctx, "P3"); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("JoinPlayer 3 err = %v, want ErrRoomFull", err)
	}
}

func TestSlowClientEvictionNeverBlocksBroadcast(t *testing.T) {
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()
	pFast, err := room.JoinPlayer(ctx, "Fast")
	if err != nil {
		t.Fatalf("JoinPlayer Fast: %v", err)
	}
	pSlow, err := room.JoinPlayer(ctx, "Slow")
	if err != nil {
		t.Fatalf("JoinPlayer Slow: %v", err)
	}

	fastConn := &ClientConn{ID: pFast.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	// Capacity 2 holds initial LOBBY_UPDATE + STATE_SYNC; next broadcast overflows and evicts slowConn.
	slowConn := &ClientConn{ID: pSlow.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}

	room.RegisterCh <- fastConn
	room.RegisterCh <- slowConn

	// Wait until fastConn sees pSlow connected (proves slowConn completed registration).
	deadline := time.After(2 * time.Second)
	for {
		var sawSlow bool
		select {
		case raw := <-fastConn.SendCh:
			var lu LobbyUpdateMsg
			if json.Unmarshal(raw, &lu) == nil && lu.Type == "LOBBY_UPDATE" {
				for _, p := range lu.Players {
					if p.ID == pSlow.ID && p.Connected {
						sawSlow = true
					}
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for slowConn registration")
		}
		if sawSlow {
			break
		}
	}

	// Healthy client must still receive subsequent broadcasts cleanly, while slowConn is evicted.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	deadline = time.After(2 * time.Second)
	for {
		var gotActive bool
		select {
		case raw := <-fastConn.SendCh:
			var sync StateSyncMsg
			if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" && sync.Phase == PhaseQuestionActive {
				gotActive = true
			}
		case <-deadline:
			t.Fatal("healthy client did not receive QUESTION_ACTIVE after slow client eviction")
		}
		if gotActive {
			break
		}
	}

	// Verify slowConn.SendCh was closed by eviction.
	closedDeadline := time.After(2 * time.Second)
	for {
		select {
		case _, open := <-slowConn.SendCh:
			if !open {
				// Unregistering an already-evicted client must be a safe no-op.
				room.UnregisterCh <- slowConn
				return
			}
		case <-closedDeadline:
			t.Fatal("expected slowConn.SendCh to be closed after eviction")
		}
	}
}

func TestPostWebhookSummaryBlocksSSRF(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()

	room := NewRoom("TEST01", sheets.DemoQuiz())
	standings := []PlayerState{{ID: "p1", Name: "Alice", Score: 1000}}

	room.postWebhookSummary(srv.URL, room.Code, room.Quiz.Title, standings)
	room.postWebhookSummary(tlsSrv.URL, room.Code, room.Quiz.Title, standings)

	if got := hits.Load(); got != 0 {
		t.Fatalf("expected SSRF dial block to prevent hitting loopback servers, got %d hits", got)
	}
}
