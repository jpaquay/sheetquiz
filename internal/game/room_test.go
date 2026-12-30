package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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
					if p.ID == pSlow.PublicID && p.Name == pSlow.Name && p.Connected {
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

	// Synchronize with the room actor so broadcastStateSync finishes visiting all clients
	// (including evicting slowConn) before we begin draining slowConn.SendCh.
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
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
			t.Fatalf("expected slowConn.SendCh to be closed after eviction (len=%d cap=%d closed=%v)", len(slowConn.SendCh), cap(slowConn.SendCh), slowConn.closed.Load())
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

func TestRoomNonBlockingHelpersAndDone(t *testing.T) {
	room := NewRoom("NB0001", sheets.DemoQuiz())
	room.Start(context.Background())

	c := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	if !room.Register(c) {
		t.Fatal("expected Register to succeed on running room")
	}
	if !room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected SendInbound to succeed on running room")
	}
	if !room.Unregister(c) {
		t.Fatal("expected Unregister to succeed on running room")
	}

	room.Stop()
	select {
	case <-room.Done():
	default:
		t.Fatal("expected Done() channel to be closed after Stop()")
	}

	if room.Register(c) {
		t.Fatal("expected Register to return false after Stop()")
	}
	if room.Unregister(c) {
		t.Fatal("expected Unregister to return false after Stop()")
	}
	if room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("expected SendInbound to return false after Stop()")
	}
}

func TestAntiSpoilerAndPeerIDRedaction(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "spoiler-test",
		Title:          "Anti-Spoiler Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:            0,
				Type:             sheets.QuestionTypeMCQ,
				Prompt:           "Double points Q?",
				Options:          []string{"Wrong", "Right"},
				CorrectIndex:     1,
				Explanation:      "Right is always right.",
				PointsMultiplier: 2,
				ImageAlt:         "Alt description",
				TimeSec:          20,
			},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	p1, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer 1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer 2: %v", err)
	}

	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Conn)
	room.Register(p2Conn)

	drainSync := func(ch chan []byte, wantPhase Phase) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(raw, &probe) == nil && probe.Type == "STATE_SYNC" {
					var sync StateSyncMsg
					if err := json.Unmarshal(raw, &sync); err != nil {
						t.Fatalf("unmarshal sync: %v", err)
					}
					if sync.Phase == wantPhase {
						return sync
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for STATE_SYNC phase=%s", wantPhase)
			}
		}
	}
	drainAck := func(ch chan []byte) AnswerAckMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(raw, &probe) == nil && probe.Type == "ANSWER_ACK" {
					var ack AnswerAckMsg
					if err := json.Unmarshal(raw, &ack); err != nil {
						t.Fatalf("unmarshal answer ack: %v", err)
					}
					return ack
				}
			case <-deadline:
				t.Fatal("timed out waiting for ANSWER_ACK")
			}
		}
	}

	lobbySync := drainSync(p1Conn.SendCh, PhaseLobby)
	// Ensure P2 is registered before starting the round so P1 answering cannot auto-reveal early.
	drainSync(p2Conn.SendCh, PhaseLobby)
	// Self ID is private to owner; peer IDs in Players must be redacted to PublicID.
	if lobbySync.Self == nil || lobbySync.Self.ID != p1.ID {
		t.Fatalf("expected Self.ID == %q, got %+v", p1.ID, lobbySync.Self)
	}
	for _, pl := range lobbySync.Players {
		if pl.ID == p1.ID || pl.ID == p2.ID {
			t.Fatalf("internal player ID leaked in STATE_SYNC.Players: %+v", pl)
		}
	}

	// Start Q0.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	activeSync := drainSync(p1Conn.SendCh, PhaseQuestionActive)
	if activeSync.Question == nil || activeSync.Question.Explanation != "" {
		t.Fatalf("explanation MUST NOT be revealed during QUESTION_ACTIVE: %+v", activeSync.Question)
	}
	if activeSync.Question.ImageAlt != "Alt description" || activeSync.Question.PointsMultiplier != 2 {
		t.Fatalf("expected image_alt and points_multiplier on active question, got %+v", activeSync.Question)
	}

	// P1 answers correctly while P2 has not answered yet.
	// Wait for ANSWER_ACK so the answer is processed on playerInboundCh before
	// reconnect registers on the higher-priority lifecycleCh.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	p1Ack := drainAck(p1Conn.SendCh)
	if !p1Ack.Accepted || p1Ack.QuestionIndex != 0 {
		t.Fatalf("expected P1 answer accepted for Q0, got %+v", p1Ack)
	}

	// P1 reconnects mid-round: STATE_SYNC must NOT leak P1's pending 2000 points or streak!
	p1Reconn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Reconn)
	reconnActive := drainSync(p1Reconn.SendCh, PhaseQuestionActive)
	if reconnActive.Self == nil || !reconnActive.Self.HasAnswered {
		t.Fatalf("expected Self.HasAnswered=true on reconnect, got %+v", reconnActive.Self)
	}
	if reconnActive.Self.Score != 0 || reconnActive.Self.Streak != 0 || reconnActive.Self.LastDelta != 0 {
		t.Fatalf("anti-spoiler violation in Self during QUESTION_ACTIVE: %+v", reconnActive.Self)
	}
	for _, pl := range reconnActive.Players {
		if pl.Score != 0 || pl.Streak != 0 || pl.LastDelta != 0 {
			t.Fatalf("anti-spoiler violation in Players during QUESTION_ACTIVE: %+v", pl)
		}
		if pl.ID == p1.ID || pl.ID == p2.ID {
			t.Fatalf("internal player ID leaked in Players: %+v", pl)
		}
	}

	// P2 answers wrong -> auto-reveal with 2x points (2000) and explanation populated.
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	reveal := drainSync(p1Reconn.SendCh, PhaseQuestionReveal)
	if reveal.Question == nil || reveal.Question.Explanation != "Right is always right." {
		t.Fatalf("expected explanation in reveal, got %+v", reveal.Question)
	}
	if reveal.Self == nil || reveal.Self.Score != 2000 || reveal.Self.LastDelta != 2000 || reveal.Self.Streak != 1 {
		t.Fatalf("expected 2x score=2000 delta=2000 streak=1 after reveal, got %+v", reveal.Self)
	}
	for _, pl := range reveal.Leaderboard {
		if pl.ID == p1.ID || pl.ID == p2.ID {
			t.Fatalf("internal player ID leaked in Leaderboard: %+v", pl)
		}
	}
}

func TestDisconnectTriggersAllConnectedAnswered(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p2, _ := room.JoinPlayer(ctx, "Bob")
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Conn)
	room.Register(p2Conn)

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	// P1 answers; P2 has not answered.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	// P2 disconnects -> P1 is the only connected player and has answered -> must auto-reveal!
	room.Unregister(p2Conn)

	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-p1Conn.SendCh:
			var sync StateSyncMsg
			if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" && sync.Phase == PhaseQuestionReveal {
				return
			}
		case <-deadline:
			t.Fatal("expected disconnect of last unanswered player to trigger QUESTION_REVEAL")
		}
	}
}

func TestRejectedAnswerEmitsAckFalse(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Conn)

	// Answering during LOBBY must emit ANSWER_ACK{accepted: false}.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})

	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-p1Conn.SendCh:
			var ack AnswerAckMsg
			if json.Unmarshal(raw, &ack) == nil && ack.Type == "ANSWER_ACK" {
				if ack.Accepted {
					t.Fatalf("expected Accepted=false for out-of-phase answer, got %+v", ack)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for ANSWER_ACK{accepted: false}")
		}
	}
}

func TestHostReopenAndRevisitStreakMath(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "streak-test",
		Title:          "Streak Test",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(quiz)
	p1, _ := room.JoinPlayer(ctx, "Alice")
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Conn)

	drainSync := func(wantPhase Phase, wantIdx int) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-p1Conn.SendCh:
				var sync StateSyncMsg
				if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" &&
					sync.Phase == wantPhase && sync.QuestionIndex == wantIdx {
					return sync
				}
			case <-deadline:
				t.Fatalf("timed out waiting for phase=%s idx=%d", wantPhase, wantIdx)
			}
		}
	}

	// Q0: correct (1000, streak 1).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	drainSync(PhaseQuestionActive, 0)
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	drainSync(PhaseQuestionReveal, 0)

	// Q1: wrong (0, streak 0).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	drainSync(PhaseQuestionActive, 1)
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1})
	q1Rev := drainSync(PhaseQuestionReveal, 1)
	if q1Rev.Self.Streak != 0 {
		t.Fatalf("expected streak 0 after wrong Q1, got %d", q1Rev.Self.Streak)
	}

	// Revisit Q0 (which was correct) -> streak MUST remain 0 (most recent Q1 was wrong).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	q0Revisit := drainSync(PhaseQuestionReveal, 0)
	if q0Revisit.Self.Streak != 0 {
		t.Fatalf("revisiting Q0 corrupted streak to %d, want 0", q0Revisit.Self.Streak)
	}

	// Reopen Q0 and answer correctly -> Q1 was wrong, so new streak must be 1 (1000 pts).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0})
	drainSync(PhaseQuestionActive, 0)
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	q0Replay := drainSync(PhaseQuestionReveal, 0)
	if q0Replay.Self.Streak != 1 || q0Replay.Self.Score != 1000 {
		t.Fatalf("unexpected stats after replaying Q0: %+v", q0Replay.Self)
	}
}

func TestNicknameSanitizationAndDeduplicationCap(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(sheets.DemoQuiz())

	// Bidi override and zero-width characters must be stripped.
	pBidi, err := room.JoinPlayer(ctx, "\u202eAli\u200bce\u2066\ufeff")
	if err != nil {
		t.Fatalf("JoinPlayer bidi: %v", err)
	}
	if pBidi.Name != "Alice" {
		t.Fatalf("expected bidi/zero-width stripped to 'Alice', got %q", pBidi.Name)
	}

	// 24-rune base name deduplicated must remain <= 24 runes.
	longName := strings.Repeat("A", 24)
	p1, err := room.JoinPlayer(ctx, longName)
	if err != nil {
		t.Fatalf("JoinPlayer long 1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, longName)
	if err != nil {
		t.Fatalf("JoinPlayer long 2: %v", err)
	}
	if utf8.RuneCountInString(p1.Name) != 24 {
		t.Fatalf("p1 len = %d, want 24", utf8.RuneCountInString(p1.Name))
	}
	if utf8.RuneCountInString(p2.Name) > 24 {
		t.Fatalf("deduplicated name %q exceeds 24-rune cap (%d runes)", p2.Name, utf8.RuneCountInString(p2.Name))
	}
	if !strings.HasSuffix(p2.Name, " #2") {
		t.Fatalf("expected deduplicated suffix ' #2', got %q", p2.Name)
	}
}

func TestAnswerNormalizationLigaturesAndNFD(t *testing.T) {
	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Cœur", "Æther", "Straße", "École"},
	}
	for _, guess := range []string{"coeur", "CŒUR", "aether", "strasse", "ecole", "e\u0301cole", "E\u0301cole!"} {
		if !IsOpenAnswerCorrect(textQ, guess) {
			t.Fatalf("expected %q to match accepted answers", guess)
		}
	}

	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"1000"},
		Tolerance:       0,
	}
	if !IsOpenAnswerCorrect(numQ, "1,000") {
		t.Fatal("expected '1,000' to match numeric target 1000")
	}
	if IsOpenAnswerCorrect(numQ, "1.0") {
		t.Fatal("expected '1.0' NOT to match numeric target 1000")
	}
}

func TestWebhookPayloadOmitsInternalIDs(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	room := NewRoom("WH0001", sheets.DemoQuiz())
	standings := []PlayerState{
		{ID: "secret-internal-id-1234", PublicID: "p1", Name: "Alice", Score: 1500, Streak: 2},
	}
	room.postWebhookSummaryWithClient(srv.Client(), srv.URL, room.Code, room.Quiz.Title, standings)

	if len(receivedBody) == 0 {
		t.Fatal("expected webhook payload to be delivered")
	}
	if strings.Contains(string(receivedBody), "secret-internal-id-1234") {
		t.Fatalf("webhook payload leaked internal player ID: %s", string(receivedBody))
	}
	if !strings.Contains(string(receivedBody), `"name":"Alice"`) || !strings.Contains(string(receivedBody), `"rank":1`) {
		t.Fatalf("unexpected webhook payload: %s", string(receivedBody))
	}
}

func TestLiveHostControlsAndRankDelta(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "host-controls",
		Title:          "Host Controls Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeText, Prompt: "Capital of France?", AcceptedAnswers: []string{"Paris"}, CorrectAnswer: "Paris", TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "2+2?", Options: []string{"3", "4"}, CorrectIndex: 1, PointsMultiplier: 2, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(quiz)

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p2, _ := room.JoinPlayer(ctx, "Bob")
	p3, _ := room.JoinPlayer(ctx, "Charlie")

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p3Conn := &ClientConn{ID: p3.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(hostConn)
	room.Register(p1Conn)
	room.Register(p2Conn)
	room.Register(p3Conn)

	drainSync := func(ch chan []byte, pred func(StateSyncMsg) bool) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var sync StateSyncMsg
				if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" && pred(sync) {
					return sync
				}
			case <-deadline:
				t.Fatal("timed out waiting for matching STATE_SYNC")
			}
		}
	}

	// 1. HOST_LOCK blocks new joins until unlocked.
	lockedTrue := true
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &lockedTrue})
	drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Locked })
	if _, err := room.JoinPlayer(ctx, "Blocked"); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked, got %v", err)
	}
	lockedFalse := false
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &lockedFalse})
	drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return !s.Locked })

	// 2. Start Q0 -> HOST_PAUSE -> HOST_EXTEND_TIMER -> resume.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 0 })

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	pausedSync := drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Paused })
	if pausedSync.RemainingMs <= 0 {
		t.Fatalf("expected RemainingMs > 0 while paused, got %d", pausedSync.RemainingMs)
	}

	// Answer while paused must be rejected with Accepted=false.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "Paris"})
	ackDeadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-p1Conn.SendCh:
			var ack AnswerAckMsg
			if json.Unmarshal(raw, &ack) == nil && ack.Type == "ANSWER_ACK" {
				if ack.Accepted {
					t.Fatalf("expected Accepted=false while paused, got %+v", ack)
				}
				goto extendedCheck
			}
		case <-ackDeadline:
			t.Fatal("timed out waiting for rejected ANSWER_ACK while paused")
		}
	}

extendedCheck:
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10})
	extSync := drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Paused && s.RemainingMs >= pausedSync.RemainingMs+9000 })
	if extSync.RemainingMs < pausedSync.RemainingMs+9000 {
		t.Fatalf("expected RemainingMs to increase by ~10s, before=%d after=%d", pausedSync.RemainingMs, extSync.RemainingMs)
	}

	// Resume Q0.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && !s.Paused && s.EndsAtUnixMs > 0 })

	// 3. P1 answers "Paris" (correct), P2 answers "Pari" (typo/wrong), P3 gets kicked by PublicID -> auto-reveal!
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "Paris"})
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "Pari"})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p3.PublicID})

	// Verify p3Conn SendCh is closed.
	kickDeadline := time.After(2 * time.Second)
	for {
		select {
		case _, open := <-p3Conn.SendCh:
			if !open {
				goto checkReveal
			}
		case <-kickDeadline:
			t.Fatal("expected kicked player's SendCh to be closed")
		}
	}

checkReveal:
	q0Rev := drainSync(hostConn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 0 })
	if len(q0Rev.Players) != 2 {
		t.Fatalf("expected 2 players after kick, got %d", len(q0Rev.Players))
	}

	// 4. HOST_OVERRIDE_ANSWER: host forgives Bob's typo ("Pari") -> marks correct=true!
	overrideTrue := true
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p2.PublicID, Correct: &overrideTrue})
	overridden := drainSync(p2Conn.SendCh, func(s StateSyncMsg) bool { return s.Self != nil && s.Self.Score == 1000 })
	if overridden.Self.Streak != 1 {
		t.Fatalf("expected Bob streak=1 after override, got %+v", overridden.Self)
	}
	// Override back to false so Alice leads #1 (1000) and Bob is #2 (0) before Q1.
	overrideFalse := false
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p2.PublicID, Correct: &overrideFalse})
	drainSync(p2Conn.SendCh, func(s StateSyncMsg) bool { return s.Self != nil && s.Self.Score == 0 })

	// 5. Play Q1 (2x points): Bob answers right (2000 pts -> #1, RankDelta +1), Alice answers wrong (1000 pts -> #2, RankDelta -1).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	drainSync(p2Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 1 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0})
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1})

	bobQ1 := drainSync(p2Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 1 })
	if bobQ1.Self == nil || bobQ1.Self.Rank != 1 || bobQ1.Self.RankDelta != 1 {
		t.Fatalf("expected Bob rank=1 rank_delta=+1, got %+v", bobQ1.Self)
	}
	aliceQ1 := drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 1 })
	if aliceQ1.Self == nil || aliceQ1.Self.Rank != 2 || aliceQ1.Self.RankDelta != -1 {
		t.Fatalf("expected Alice rank=2 rank_delta=-1, got %+v", aliceQ1.Self)
	}
}

func TestScoreAndLastDeltaOnlyIncludeRevealedQuestions(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "unrevealed-score",
		Title:          "Anti-Spoiler Score Test",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(quiz)

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p2, _ := room.JoinPlayer(ctx, "Bob")
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(hostConn)
	room.Register(p1Conn)
	room.Register(p2Conn)

	drainSync := func(ch chan []byte, pred func(StateSyncMsg) bool) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var sync StateSyncMsg
				if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" && pred(sync) {
					return sync
				}
			case <-deadline:
				t.Fatal("timed out waiting for matching STATE_SYNC")
			}
		}
	}

	// Start Q0; only P1 answers correctly (Q0 remains unrevealed).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 0 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	ackDeadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-p1Conn.SendCh:
			var ack AnswerAckMsg
			if json.Unmarshal(raw, &ack) == nil && ack.Type == "ANSWER_ACK" {
				if !ack.Accepted {
					t.Fatalf("expected P1 answer accepted, got %+v", ack)
				}
				goto checkUnrevealed
			}
		case <-ackDeadline:
			t.Fatal("timed out waiting for P1 ANSWER_ACK")
		}
	}

checkUnrevealed:
	// Host switches to LEADERBOARD without revealing Q0 -> MUST NOT leak Q0's 1000 points or LastDelta!
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard})
	lbSync := drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseLeaderboard })
	if lbSync.Self.Score != 0 || lbSync.Self.LastDelta != 0 {
		t.Fatalf("SPOILER: unrevealed Q0 points leaked on LEADERBOARD: %+v", lbSync.Self)
	}
	for _, pl := range lbSync.Players {
		if pl.Score != 0 || pl.LastDelta != 0 {
			t.Fatalf("SPOILER: unrevealed Q0 points leaked in Players on LEADERBOARD: %+v", pl)
		}
	}

	// Host jumps to Q1 while Q0 is still unrevealed -> P1's score on Q1 MUST still be 0!
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	q1Sync := drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 1 })
	if q1Sync.Self.Score != 0 {
		t.Fatalf("SPOILER: unrevealed Q0 score leaked during Q1: %+v", q1Sync.Self)
	}

	// Now go back to Q0 and reveal it -> 1000 pts appear!
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 0 })
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	q0Rev := drainSync(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 0 })
	if q0Rev.Self.Score != 1000 || q0Rev.Self.LastDelta != 1000 {
		t.Fatalf("expected score=1000 last_delta=1000 after Q0 reveal, got %+v", q0Rev.Self)
	}
}

func TestKickedPlayerCannotReconnect(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(sheets.DemoQuiz())

	p1, _ := room.JoinPlayer(ctx, "Troll")
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.Register(p1Conn)

	// Wait until p1Conn receives initial STATE_SYNC.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-p1Conn.SendCh:
			var sync StateSyncMsg
			if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" {
				goto kickNow
			}
		case <-deadline:
			t.Fatal("timed out waiting for initial STATE_SYNC")
		}
	}

kickNow:
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p1.PublicID})

	var sawKicked bool
	kickDeadline := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case raw, ok := <-p1Conn.SendCh:
			if !ok {
				open = false
				break
			}
			var msg struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal(raw, &msg) == nil && msg.Type == "KICKED" {
				sawKicked = true
			}
		case <-kickDeadline:
			t.Fatal("timed out waiting for KICKED frame & channel close")
		}
	}
	if !sawKicked {
		t.Fatal("expected kicked player to receive KICKED message")
	}

	// Reconnecting with the kicked player's ID must receive KICKED and close immediately, never STATE_SYNC.
	reconn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.Register(reconn)
	var reconnSawKicked bool
	reconnDeadline := time.After(2 * time.Second)
	for open := true; open; {
		select {
		case raw, ok := <-reconn.SendCh:
			if !ok {
				open = false
				break
			}
			var msg struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &msg) == nil {
				if msg.Type == "STATE_SYNC" {
					t.Fatal("kicked player MUST NOT receive STATE_SYNC on reconnect")
				}
				if msg.Type == "KICKED" {
					reconnSawKicked = true
				}
			}
		case <-reconnDeadline:
			t.Fatal("timed out waiting for kicked reconnect rejection")
		}
	}
	if !reconnSawKicked {
		t.Fatal("expected kicked reconnect to receive KICKED frame")
	}
	if room.ConnectedCount() != 0 {
		t.Fatalf("expected ConnectedCount=0 after kicked reconnect rejection, got %d", room.ConnectedCount())
	}
}

func TestHostOverrideAnswerRecomputesDownstreamStreaksAndSpeed(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "override-streak",
		Title:          "Override Streak Test",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeText, Prompt: "Q0", AcceptedAnswers: []string{"Paris"}, CorrectAnswer: "Paris", TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(quiz)

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Conn)

	drainSync := func(pred func(StateSyncMsg) bool) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-p1Conn.SendCh:
				var sync StateSyncMsg
				if json.Unmarshal(raw, &sync) == nil && sync.Type == "STATE_SYNC" && pred(sync) {
					return sync
				}
			case <-deadline:
				t.Fatal("timed out waiting for STATE_SYNC")
			}
		}
	}

	// Q0 wrong, Q1 right, Q2 right.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 0 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "Pari"})
	drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 0 })

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 1 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0})
	q1Rev := drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 1 })

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2})
	drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 2 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Choice: 0})
	q2Rev := drainSync(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 2 })

	baseScore := q2Rev.Self.Score
	if q1Rev.Self.Streak != 1 || q2Rev.Self.Streak != 2 || baseScore < 2000 {
		t.Fatalf("unexpected pre-override state: q1=%+v q2=%+v", q1Rev.Self, q2Rev.Self)
	}

	// Override Q0 (while on Q2!) to true -> Q0 gets speed pts (>=990), AND Q1 (+100) + Q2 (+100) streak bonuses must recompute!
	overrideTrue := true
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.PublicID, Correct: &overrideTrue})
	afterTrue := drainSync(func(s StateSyncMsg) bool { return s.Self != nil && s.Self.Streak == 3 })
	// Base + Q0 (~1000) + 100 (Q1 streak 1->2) + 100 (Q2 streak 2->3).
	if afterTrue.Self.Score < baseScore+1100 {
		t.Fatalf("expected downstream streak bonuses to recompute: before=%d after=%d", baseScore, afterTrue.Self.Score)
	}

	// Override Q0 back to false -> exact restoration to baseScore and streak 2!
	overrideFalse := false
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.PublicID, Correct: &overrideFalse})
	afterFalse := drainSync(func(s StateSyncMsg) bool { return s.Self != nil && s.Self.Streak == 2 })
	if afterFalse.Self.Score != baseScore {
		t.Fatalf("expected score restored to %d, got %d", baseScore, afterFalse.Self.Score)
	}
}

func TestQuestionStatsPodiumStatsAndHostOnlyAnswerCount(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "stats-test",
		Title:          "Stats Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, ImageURL: "https://example.com/q0.png", ImageAlt: "Chart", TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 20},
		},
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(quiz)

	p1, _ := room.JoinPlayer(ctx, "Alice")
	p2, _ := room.JoinPlayer(ctx, "Bob")
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(hostConn)
	room.Register(p1Conn)
	room.Register(p2Conn)

	drainHost := func(pred func(StateSyncMsg) bool) (StateSyncMsg, bool) {
		t.Helper()
		var sawAnswerCount bool
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-hostConn.SendCh:
				var probe struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(raw, &probe)
				if probe.Type == "ANSWER_COUNT" {
					sawAnswerCount = true
					continue
				}
				if probe.Type == "STATE_SYNC" {
					var sync StateSyncMsg
					if json.Unmarshal(raw, &sync) == nil && pred(sync) {
						return sync, sawAnswerCount
					}
				}
			case <-deadline:
				t.Fatal("timed out waiting for host STATE_SYNC")
			}
		}
	}

	drainPlayerNoAnswerCount := func(ch chan []byte, pred func(StateSyncMsg) bool) StateSyncMsg {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(raw, &probe)
				if probe.Type == "ANSWER_COUNT" {
					t.Fatal("player connection must not receive ANSWER_COUNT frames")
				}
				if probe.Type == "STATE_SYNC" {
					var sync StateSyncMsg
					if json.Unmarshal(raw, &sync) == nil && pred(sync) {
						return sync
					}
				}
			case <-deadline:
				t.Fatal("timed out waiting for player STATE_SYNC")
			}
		}
	}

	hostLobby, _ := drainHost(func(s StateSyncMsg) bool { return s.Phase == PhaseLobby })
	if len(hostLobby.Questions) != 2 || hostLobby.Questions[0].ImageURL != "https://example.com/q0.png" || hostLobby.Questions[0].ImageAlt != "Chart" {
		t.Fatalf("expected host QuestionNavItem image metadata, got %+v", hostLobby.Questions)
	}

	// Q0: P1 correct first, P2 wrong.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	hostActive, _ := drainHost(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 0 })
	if hostActive.QuestionStats != nil || hostActive.PodiumStats != nil {
		t.Fatalf("stats must be nil during QUESTION_ACTIVE: q=%+v p=%+v", hostActive.QuestionStats, hostActive.PodiumStats)
	}
	drainPlayerNoAnswerCount(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive })

	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	time.Sleep(5 * time.Millisecond)
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})

	hostRev0, sawAC := drainHost(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 0 })
	if !sawAC {
		t.Fatal("expected host to receive ANSWER_COUNT")
	}
	drainPlayerNoAnswerCount(p1Conn.SendCh, func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 0 })

	if hostRev0.QuestionStats == nil || hostRev0.QuestionStats.AnsweredCount != 2 || hostRev0.QuestionStats.CorrectCount != 2 || hostRev0.QuestionStats.AccuracyPct != 100 {
		t.Fatalf("unexpected Q0 stats: %+v", hostRev0.QuestionStats)
	}
	if hostRev0.QuestionStats.FastestCorrect == nil || hostRev0.QuestionStats.FastestCorrect.ID != p1.PublicID {
		t.Fatalf("expected fastest_correct PublicID=%q, got %+v", p1.PublicID, hostRev0.QuestionStats.FastestCorrect)
	}

	// Q1: P1 correct, P2 wrong -> Podium.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	drainHost(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionActive && s.QuestionIndex == 1 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1})
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0})
	q1Rev, _ := drainHost(func(s StateSyncMsg) bool { return s.Phase == PhaseQuestionReveal && s.QuestionIndex == 1 })
	if q1Rev.QuestionStats == nil || q1Rev.QuestionStats.CorrectCount != 1 || q1Rev.QuestionStats.AccuracyPct != 50 {
		t.Fatalf("unexpected Q1 stats: %+v", q1Rev.QuestionStats)
	}

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
	podium, _ := drainHost(func(s StateSyncMsg) bool { return s.Phase == PhasePodium })
	if podium.PodiumStats == nil || podium.PodiumStats.TotalQuestionsPlayed != 2 || podium.PodiumStats.AvgAccuracyPct != 75 {
		t.Fatalf("unexpected podium stats: %+v", podium.PodiumStats)
	}
	if podium.PodiumStats.LongestStreakPlayer == nil || podium.PodiumStats.LongestStreakPlayer.ID != p1.PublicID || podium.PodiumStats.LongestStreakPlayer.Streak != 2 {
		t.Fatalf("unexpected longest_streak_player: %+v", podium.PodiumStats.LongestStreakPlayer)
	}
	if podium.PodiumStats.FastestPlayer == nil || podium.PodiumStats.FastestPlayer.ID == p1.ID || podium.PodiumStats.FastestPlayer.ID == p2.ID {
		t.Fatalf("podium fastest_player leaked internal ID or missing: %+v", podium.PodiumStats.FastestPlayer)
	}
}

func TestStandingsDoesNotTouchTTLOrRegisterObserver(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(sheets.DemoQuiz())
	p1, _ := room.JoinPlayer(ctx, "Alice")

	lastBefore := room.LastActivity()
	time.Sleep(15 * time.Millisecond)

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if len(standings) != 1 || standings[0].ID != p1.PublicID || standings[0].Name != "Alice" {
		t.Fatalf("unexpected standings: %+v", standings)
	}
	if room.ConnectedCount() != 0 {
		t.Fatalf("Standings must not register a client, ConnectedCount=%d", room.ConnectedCount())
	}
	if !room.LastActivity().Equal(lastBefore) {
		t.Fatalf("Standings must not mutate LastActivity: before=%v after=%v", lastBefore, room.LastActivity())
	}
}

func TestHubEmptyRoomSweepAndCloseRace(t *testing.T) {
	hub := NewHub(10*time.Second, time.Hour)
	hub.emptyTTL = 20 * time.Millisecond

	emptyRoom, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom empty: %v", err)
	}
	activeRoom, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom active: %v", err)
	}
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	activeRoom.Register(hostConn)

	// Wait until hostConn receives initial STATE_SYNC so ConnectedCount() == 1.
	select {
	case <-hostConn.SendCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for activeRoom STATE_SYNC")
	}

	time.Sleep(35 * time.Millisecond)
	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("expected only empty room swept (1), got %d", swept)
	}
	if _, ok := hub.GetRoom(emptyRoom.Code); ok {
		t.Fatal("expected emptyRoom to be evicted")
	}
	if _, ok := hub.GetRoom(activeRoom.Code); !ok {
		t.Fatal("expected activeRoom with connected host to remain")
	}

	hub.Close()
	if _, err := hub.CreateRoom(sheets.DemoQuiz()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom after Close err = %v, want ErrRoomClosed", err)
	}

	// Unstarted room Stop() must not deadlock.
	unstarted := NewRoom("UNSTRT", sheets.DemoQuiz())
	unstarted.Stop()
}

func TestOpenAnswerUnicodeCfMinusAndCentralEuropean(t *testing.T) {
	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Paris", "Łódź", "Český", "Øresund"},
	}
	for _, guess := range []string{"pa\u200bris", "pa\u00adris", "lodz", "cesky", "oresund"} {
		if !IsOpenAnswerCorrect(textQ, guess) {
			t.Fatalf("expected %q to match accepted answers", guess)
		}
	}

	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"-42.5"},
		Tolerance:       0,
	}
	if !IsOpenAnswerCorrect(numQ, "\u221242,5") {
		t.Fatal("expected Unicode minus '−42,5' to match -42.5")
	}
}

func TestQuestionImageURLDeliveredInStateSync(t *testing.T) {
	const fileID = "1aBcDeFgHiJkLmNoPqRsTuVwXyZ012345"
	const directURL = "https://storage.googleapis.com/my-bucket/shelf.jpg"
	const wantDriveURL = "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600"

	metaCSV := "title,default_time_sec,scoring_mode\nImage Test,20,standard\n"
	qCSV := strings.Join([]string{
		"type,question,option_a,option_b,correct_option,correct_answer,tolerance,time_sec,image_url",
		"number,How many comics?,,,,450,50,20,https://drive.google.com/file/d/" + fileID + "/view?usp=sharing",
		"mcq,Direct photo?,Yes,No,A,,,15," + directURL,
	}, "\n")

	quiz, err := sheets.ParseCSV("img-test", strings.NewReader(metaCSV), strings.NewReader(qCSV))
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if len(quiz.Questions) != 2 {
		t.Fatalf("len(Questions) = %d, want 2", len(quiz.Questions))
	}

	ctx := context.Background()
	hub := NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p1, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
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
				if sync.Phase == wantPhase && sync.QuestionIndex == wantIdx {
					return sync
				}
			case <-deadline:
				t.Fatalf("timed out waiting for STATE_SYNC phase=%s idx=%d", wantPhase, wantIdx)
			}
		}
	}

	drainSync(hostConn.SendCh, PhaseLobby, 0)
	drainSync(p1Conn.SendCh, PhaseLobby, 0)

	// Q0: Drive share URL -> normalized thumbnail URL for both host and player in ACTIVE and REVEAL.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	h0Active := drainSync(hostConn.SendCh, PhaseQuestionActive, 0)
	p0Active := drainSync(p1Conn.SendCh, PhaseQuestionActive, 0)
	if h0Active.Question == nil || h0Active.Question.ImageURL != wantDriveURL {
		t.Fatalf("host Q0 active image_url = %+v, want %q", h0Active.Question, wantDriveURL)
	}
	if p0Active.Question == nil || p0Active.Question.ImageURL != wantDriveURL {
		t.Fatalf("player Q0 active image_url = %+v, want %q", p0Active.Question, wantDriveURL)
	}

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	h0Reveal := drainSync(hostConn.SendCh, PhaseQuestionReveal, 0)
	p0Reveal := drainSync(p1Conn.SendCh, PhaseQuestionReveal, 0)
	if h0Reveal.Question == nil || h0Reveal.Question.ImageURL != wantDriveURL {
		t.Fatalf("host Q0 reveal image_url = %+v, want %q", h0Reveal.Question, wantDriveURL)
	}
	if p0Reveal.Question == nil || p0Reveal.Question.ImageURL != wantDriveURL {
		t.Fatalf("player Q0 reveal image_url = %+v, want %q", p0Reveal.Question, wantDriveURL)
	}

	// Q1: Direct GCS URL -> delivered unchanged for both host and player.
	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}
	h1Active := drainSync(hostConn.SendCh, PhaseQuestionActive, 1)
	p1Active := drainSync(p1Conn.SendCh, PhaseQuestionActive, 1)
	if h1Active.Question == nil || h1Active.Question.ImageURL != directURL {
		t.Fatalf("host Q1 active image_url = %+v, want %q", h1Active.Question, directURL)
	}
	if p1Active.Question == nil || p1Active.Question.ImageURL != directURL {
		t.Fatalf("player Q1 active image_url = %+v, want %q", p1Active.Question, directURL)
	}

	room.InboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	h1Reveal := drainSync(hostConn.SendCh, PhaseQuestionReveal, 1)
	p1Reveal := drainSync(p1Conn.SendCh, PhaseQuestionReveal, 1)
	if h1Reveal.Question == nil || h1Reveal.Question.ImageURL != directURL {
		t.Fatalf("host Q1 reveal image_url = %+v, want %q", h1Reveal.Question, directURL)
	}
	if p1Reveal.Question == nil || p1Reveal.Question.ImageURL != directURL {
		t.Fatalf("player Q1 reveal image_url = %+v, want %q", p1Reveal.Question, directURL)
	}
}

func buildBenchQuiz() *sheets.QuizSpec {
	questions := make([]sheets.QuestionSpec, 20)
	for i := range questions {
		questions[i] = sheets.QuestionSpec{
			Index:        i,
			Type:         sheets.QuestionTypeMCQ,
			Prompt:       fmt.Sprintf("Question %d prompt text for benchmark?", i+1),
			Options:      []string{"Alpha", "Beta", "Gamma", "Delta"},
			CorrectIndex: i % 4,
			Explanation:  "Benchmark explanation.",
			TimeSec:      20,
		}
	}
	return &sheets.QuizSpec{
		SheetID:        "bench",
		Title:          "Benchmark 200 Players",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions:      questions,
	}
}

func BenchmarkBroadcastStateSync200Players(b *testing.B) {
	ctx := context.Background()
	room := NewRoom("BENCH1", buildBenchQuiz())
	room.Phase = PhaseQuestionReveal
	room.QIndex = 0
	room.QuestionStatuses[0] = QuestionRevealed
	room.CompletedOrder = []int{0}

	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4096)}
	room.addClient(host)
	for i := 0; i < 200; i++ {
		p, err := room.handleJoin(fmt.Sprintf("Player_%03d", i))
		if err != nil {
			b.Fatalf("handleJoin: %v", err)
		}
		room.Players[p.ID].Connected = true
		room.Players[p.ID].Answers[0] = RoundAnswer{Choice: i % 4, Correct: i%4 == 0, Points: 950, ResponseMs: int64(500 + i*10)}
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4096)}
		room.addClient(c)
	}
	room.recomputeAllStats()

	// Drain channels asynchronously so Enqueue never evicts during benchmark.
	stopDrain := make(chan struct{})
	defer close(stopDrain)
	for _, c := range room.Clients {
		go func(ch chan []byte) {
			for {
				select {
				case <-ch:
				case <-stopDrain:
					return
				}
			}
		}(c.SendCh)
	}
	_ = ctx

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		room.broadcastStateSync()
	}
}

func BenchmarkAnswerBurst200Players(b *testing.B) {
	ctx := context.Background()
	quiz := buildBenchQuiz()
	hub := NewHub(30*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		b.Fatalf("CreateRoom: %v", err)
	}

	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4096)}
	room.Register(host)
	stopDrain := make(chan struct{})
	defer close(stopDrain)
	go func() {
		for {
			select {
			case <-host.SendCh:
			case <-stopDrain:
				return
			}
		}
	}()

	players := make([]PlayerState, 200)
	for i := 0; i < 200; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Player_%03d", i))
		if err != nil {
			b.Fatalf("JoinPlayer: %v", err)
		}
		players[i] = p
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
		room.Register(c)
		go func(ch chan []byte) {
			for {
				select {
				case <-ch:
				case <-stopDrain:
					return
				}
			}
		}(c.SendCh)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		qIdx := i % len(quiz.Questions)
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: qIdx})
		for j := 0; j < 200; j++ {
			room.SendInbound(InboundMsg{
				PlayerID:      players[j].ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: qIdx,
				Choice:        j % 4,
			})
		}
		// Synchronize via Info actor query after each burst.
		if _, err := room.Info(ctx); err != nil {
			b.Fatalf("Info: %v", err)
		}
	}
}

func drainStateSync(t *testing.T, ch <-chan []byte, pred func(StateSyncMsg) bool) StateSyncMsg {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case raw := <-ch:
			var env struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(raw, &env) != nil || env.Type != "STATE_SYNC" {
				continue
			}
			var msg StateSyncMsg
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("unmarshal STATE_SYNC: %v", err)
			}
			if pred == nil || pred(msg) {
				return msg
			}
		case <-deadline:
			t.Fatal("timed out waiting for matching STATE_SYNC")
			return StateSyncMsg{}
		}
	}
}

func TestWaitForReadAndPracticeQuestions(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "test-practice",
		Title:          "Family Quiz",
		Lang:           "fr",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     true,
				Prompt:       "Question d'essai",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     false,
				Prompt:       "Vraie question",
				Options:      []string{"C", "D"},
				CorrectIndex: 1,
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
	if err := room.SetWaitForRead(true); err != nil {
		t.Fatalf("SetWaitForRead: %v", err)
	}

	p1, err := room.JoinPlayer(ctx, "Manon")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(hostConn)
	room.Register(p1Conn)
	drainStateSync(t, hostConn.SendCh, nil)
	drainStateSync(t, p1Conn.SendCh, nil)

	// Start Q0 (practice + wait_for_read => Reading: true)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	readingSync := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.Reading
	})
	if readingSync.ScoredTotal != 1 || readingSync.ScoredCompleted != 0 || readingSync.QuizLang != "fr" {
		t.Fatalf("unexpected readingSync fields: %+v", readingSync)
	}

	// Player answers during Reading => rejected with Reason "reading"
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	var gotReadingErr bool
	deadline := time.After(2 * time.Second)
	for !gotReadingErr {
		select {
		case raw := <-p1Conn.SendCh:
			var ack AnswerAckMsg
			if json.Unmarshal(raw, &ack) == nil && ack.Type == "ANSWER_ACK" && !ack.Accepted && ack.Reason == "reading" {
				gotReadingErr = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for reading ANSWER_ACK error")
		}
	}

	// Wrong ExpectedQuestionIndex should NOT unlock timer
	wrongIdx := 1
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx})
	// Next HOST_START_TIMER with ExpectedQuestionIndex == 0 still unlocks Reading (WaitForRead stayed true).
	rightIdx := 0
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx})
	activeSync := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && !m.Reading
	})
	if !activeSync.WaitForRead {
		t.Fatal("expected WaitForRead to be true on activeSync")
	}
	if activeSync.Question == nil || !activeSync.Question.Practice {
		t.Fatalf("expected active Q0 to be marked Practice: %+v", activeSync.Question)
	}

	// Correct answer on Practice question awards 0 pts and keeps streak 0, auto-advances to Reveal
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	_ = drainStateSync(t, p1Conn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionReveal && m.Self != nil && m.Self.LastCorrect
	})
	revealHost := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionReveal
	})
	if len(revealHost.Players) != 1 || revealHost.Players[0].Score != 0 || revealHost.Players[0].Streak != 0 {
		t.Fatalf("practice answer should not award points or streak: %+v", revealHost.Players)
	}

	// HOST_NEXT from practice reveal skips PhaseLeaderboard directly to Q1 (Reading: true)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	q1Reading := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 && m.Reading
	})
	q1Idx := 1
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &q1Idx})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 && !m.Reading
	})
	_ = q1Reading

	// Answer Q1 (scored) correctly => score > 0, streak 1, PodiumStats reflects only 1 scored question
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 1
	})
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
	podium := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return m.Phase == PhasePodium
	})
	if len(podium.Leaderboard) != 1 || podium.Leaderboard[0].Score != 1000 || podium.Leaderboard[0].Streak != 1 {
		t.Fatalf("expected 1000 pts and streak 1 on scored Q1, got %+v", podium.Leaderboard)
	}
	if podium.PodiumStats == nil || podium.PodiumStats.TotalQuestionsPlayed != 1 || podium.PodiumStats.AvgAccuracyPct != 100 {
		t.Fatalf("expected PodiumStats TotalQuestionsPlayed=1 AvgAccuracyPct=100 (excluding practice), got %+v", podium.PodiumStats)
	}
}

func TestReclaimOfflineSeatAndHostMerge(t *testing.T) {
	quiz := &sheets.QuizSpec{
		SheetID:        "test-reclaim",
		Title:          "Reclaim Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 20},
		},
	}
	ctx := context.Background()
	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	p1, _, err := room.JoinOrReclaimPlayer(ctx, "Mamie", "")
	if err != nil {
		t.Fatalf("JoinOrReclaimPlayer: %v", err)
	}
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	p1Conn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(hostConn)
	room.Register(p1Conn)

	// Start Q0, Mamie answers correctly, then disconnects and room locks.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionReveal })

	room.Unregister(p1Conn)
	locked := true
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Locked })

	// Cookie token silent reclaim succeeds even while room is locked and preserves ID & score.
	reclaimedCookie, isCookieReclaimed, err := room.JoinOrReclaimPlayer(ctx, "", p1.ID)
	if err != nil || !isCookieReclaimed || reclaimedCookie.ID != p1.ID || reclaimedCookie.Score != 1000 {
		t.Fatalf("cookie reclaim failed while locked: player=%+v reclaimed=%v err=%v", reclaimedCookie, isCookieReclaimed, err)
	}

	// Unauthenticated (cookieless) nickname reclaim MUST be rejected while room is locked.
	if _, _, err := room.JoinOrReclaimPlayer(ctx, "mamie", ""); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked on cookieless nickname reclaim while locked, got %v", err)
	}

	// After unlocking, offline nickname reclaim succeeds cleanly and preserves ID & score.
	unlocked := false
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &unlocked})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return !m.Locked })
	reclaimed, isReclaimed, err := room.JoinOrReclaimPlayer(ctx, "mamie", "")
	if err != nil || !isReclaimed || reclaimed.ID != p1.ID || reclaimed.Score != 1000 {
		t.Fatalf("offline nickname reclaim after unlock failed: player=%+v reclaimed=%v err=%v", reclaimed, isReclaimed, err)
	}

	// Host duplicate merge: Mamie connects, a duplicate "Mamie #2" joins, answers Q1, and host merges Mamie #2 -> Mamie.
	p1Reconn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p1Reconn)
	p2, _, err := room.JoinOrReclaimPlayer(ctx, "Mamie #2", "")
	if err != nil {
		t.Fatalf("Join duplicate: %v", err)
	}
	p2Conn := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	room.Register(p2Conn)

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard })
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 })
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0})
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1})
	_ = drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 1 })

	room.SendInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: p2.ID,
		TargetPlayerID: p1.ID,
	})
	mergedSync := drainStateSync(t, hostConn.SendCh, func(m StateSyncMsg) bool {
		return len(m.Players) == 1 && m.Players[0].Score == 2100
	})
	if mergedSync.Players[0].Name != "Mamie" || (mergedSync.Players[0].ID != p1.ID && mergedSync.Players[0].ID != p1.PublicID) || mergedSync.Players[0].Streak != 2 {
		t.Fatalf("expected merged score 2100 & streak 2 on Mamie (%q / %q), got %+v", p1.ID, p1.PublicID, mergedSync.Players)
	}
}

func TestWSDisconnectSlowClientAndStaleUnregisterCleanup(t *testing.T) {
	// 1. Bounded buffering & DroppedFrames counter: full buffer increments count; closed conn does not.
	bounded := &ClientConn{SendCh: make(chan []byte, 1)}
	if !bounded.Enqueue([]byte("first")) {
		t.Fatal("expected first enqueue to succeed")
	}
	if bounded.Enqueue([]byte("overflow")) {
		t.Fatal("expected second enqueue on full buffer to drop")
	}
	if got := bounded.DroppedFrames(); got != 1 {
		t.Fatalf("DroppedFrames = %d, want 1", got)
	}
	bounded.closeSend()
	if bounded.Enqueue([]byte("after-close")) {
		t.Fatal("expected enqueue after close to return false")
	}
	if got := bounded.DroppedFrames(); got != 1 {
		t.Fatalf("DroppedFrames after close = %d, want 1", got)
	}

	// 2. Stale unregister on the same *websocket.Conn must not evict replacement ClientConn.
	hub := NewHub(30*time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()
	p1, _, err := room.JoinOrReclaimPlayer(ctx, "Alice", "")
	if err != nil {
		t.Fatalf("Join p1: %v", err)
	}
	sharedWS := new(websocket.Conn)
	oldConn := &ClientConn{ID: p1.ID, Conn: sharedWS, SendCh: make(chan []byte, 8)}
	newConn := &ClientConn{ID: p1.ID, Conn: sharedWS, SendCh: make(chan []byte, 8)}
	room.Register(oldConn)
	room.Register(newConn)
	room.Unregister(oldConn)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !oldConn.closed.Load() {
		t.Fatal("expected stale oldConn to be closed")
	}
	if newConn.closed.Load() {
		t.Fatal("stale unregister must not close active replacement newConn")
	}
	if got := room.ConnectedCount(); got != 1 {
		t.Fatalf("ConnectedCount = %d, want 1", got)
	}

	// 3. sendToClient(nil, ...) must safely return false without panicking.
	if room.sendToClient(nil, []byte("{}")) {
		t.Fatal("sendToClient(nil) should return false")
	}

	// 4. UnregisterCh client queued before shutdown is drained and closed cleanly; Hub.Close waits for gcLoop.
	queued := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}
	room.Stop()
	room.UnregisterCh <- queued
	room.shutdown()
	if !queued.closed.Load() {
		t.Fatal("expected shutdown to drain and close queued UnregisterCh client")
	}
	hub.Close()
	select {
	case <-hub.gcDone:
	default:
		t.Fatal("expected Hub.Close to wait for gcLoop exit")
	}
}

func TestWebSocketConnectionCapsPerPlayerAndHost(t *testing.T) {
	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()
	p1, _, err := room.JoinOrReclaimPlayer(ctx, "Alice", "")
	if err != nil {
		t.Fatalf("Join p1: %v", err)
	}

	// Register MaxConnsPerPlayer + 2 connections for Alice -> capped at MaxConnsPerPlayer, oldest evicted.
	playerConns := make([]*ClientConn, MaxConnsPerPlayer+2)
	for i := range playerConns {
		playerConns[i] = &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		room.Register(playerConns[i])
	}
	// Register MaxConnsPerHost + 2 host connections -> capped at MaxConnsPerHost, oldest evicted.
	hostConns := make([]*ClientConn, MaxConnsPerHost+2)
	for i := range hostConns {
		hostConns[i] = &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		room.Register(hostConns[i])
	}

	// Force actor sync before reading ConnectedCount / checking closed channels.
	_, err = room.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if got, want := room.ConnectedCount(), MaxConnsPerPlayer+MaxConnsPerHost; got != want {
		t.Fatalf("ConnectedCount = %d, want %d", got, want)
	}
	for i := 0; i < 2; i++ {
		if !playerConns[i].closed.Load() {
			t.Fatalf("expected oldest player conn %d to be closed", i)
		}
		if !hostConns[i].closed.Load() {
			t.Fatalf("expected oldest host conn %d to be closed", i)
		}
	}
	if playerConns[MaxConnsPerPlayer+1].closed.Load() || hostConns[MaxConnsPerHost+1].closed.Load() {
		t.Fatal("newest player/host connections should remain open")
	}
}

func BenchmarkRoomBroadcastStateSync(b *testing.B) {
	qList := make([]sheets.QuestionSpec, 50)
	for i := range qList {
		qList[i] = sheets.QuestionSpec{
			Index:        i,
			Type:         sheets.QuestionTypeMCQ,
			Prompt:       fmt.Sprintf("Question %d?", i+1),
			Options:      []string{"Alpha", "Beta", "Gamma", "Delta"},
			CorrectIndex: 1,
			TimeSec:      20,
		}
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "bench-room",
		Title:          "Benchmark Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions:      qList,
	}
	hub := NewHub(30*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		b.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		p, _, err := room.JoinOrReclaimPlayer(ctx, fmt.Sprintf("P%02d", i), "")
		if err != nil {
			b.Fatalf("Join: %v", err)
		}
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4096)}
		room.Register(c)
		go func(ch chan []byte) {
			for range ch {
			}
		}(c.SendCh)
	}
	for h := 0; h < 3; h++ {
		hc := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4096)}
		room.Register(hc)
		go func(ch chan []byte) {
			for range ch {
			}
		}(hc.SendCh)
	}
	_, _ = room.Info(ctx)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap := room.buildStateSyncSnapshot()
		room.broadcastStateSyncWithSnapshot(&snap)
	}
}

func BenchmarkClientConnEnqueue(b *testing.B) {
	conn := &ClientConn{
		ID:     "bench-player",
		SendCh: make(chan []byte, 4),
	}
	payload := []byte(`{"type":"STATE_SYNC","phase":"LOBBY"}`)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !conn.Enqueue(payload) {
			b.Fatal("expected Enqueue to succeed with drained channel")
		}
		<-conn.SendCh
	}
}

func BenchmarkNormalizeAnswerText(b *testing.B) {
	samples := []string{
		"Crème brûlée!",
		"Cœur d'œuvre",
		"Straße — München",
		"  École Supérieure\u200b  ",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = normalizeAnswerText(samples[i%len(samples)])
	}
}
