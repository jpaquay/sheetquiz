package game

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func newErrorPathRoom(code string, questions []sheets.QuestionSpec) *Room {
	return NewRoom(code, &sheets.QuizSpec{
		Title:          "Error Path Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions:      questions,
	})
}

func boolPtr(b bool) *bool { return &b }
func intPtr(i int) *int    { return &i }

func TestHandleInboundAuthorizationAndBoundaryGuards(t *testing.T) {
	r := newErrorPathRoom("ERR1", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		{Index: 1, Type: sheets.QuestionTypeText, Prompt: "Q2", AcceptedAnswers: []string{"ok"}, CorrectAnswer: "ok", TimeSec: 15},
	})
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	p1, _, err := r.handleJoinWithCookie("Alice", "")
	if err != nil {
		t.Fatalf("join Alice: %v", err)
	}
	p2, _, err := r.handleJoinWithCookie("Bob", "")
	if err != nil {
		t.Fatalf("join Bob: %v", err)
	}
	c1 := &ClientConn{ID: p1.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 32)}
	c2 := &ClientConn{ID: p2.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 32)}
	r.handleRegister(c1)
	r.handleRegister(c2)

	// Non-host attempts every host command: state must remain PhaseLobby and unlocked.
	hostCmds := []InboundMsg{
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_NEXT"},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_START_TIMER"},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_CONFIG", WaitForRead: boolPtr(true)},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_MERGE_PLAYER", SourcePlayerID: p1.ID, TargetPlayerID: p2.ID},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_GOTO", QuestionIndex: 0},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_REOPEN", QuestionIndex: 0},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_PHASE", Phase: PhasePodium},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_KICK", TargetPlayerID: p2.ID},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_LOCK", Locked: boolPtr(true)},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_PAUSE"},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_EXTEND_TIMER", Seconds: 10},
		{IsHost: false, PlayerID: p1.ID, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p2.ID, Correct: boolPtr(true)},
	}
	for _, cmd := range hostCmds {
		r.handleInbound(cmd, timer)
	}
	if r.Phase != PhaseLobby || r.Locked || len(r.Players) != 2 || r.WaitForRead {
		t.Fatalf("non-host altered room state: phase=%s locked=%v players=%d wfr=%v", r.Phase, r.Locked, len(r.Players), r.WaitForRead)
	}

	// Host boundary no-ops.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: -1}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 99}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: -1}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 99}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: p1.ID, TargetPlayerID: p1.ID}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: "missing", TargetPlayerID: p1.ID}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: "missing"}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer) // not active
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.ID, Correct: nil}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.ID, Correct: boolPtr(true)}, timer) // unrevealed
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 99, TargetPlayerID: p1.ID, Correct: boolPtr(true)}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: "unknown-player", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)

	if r.Phase != PhaseLobby || len(r.Players) != 2 {
		t.Fatalf("unexpected state after host no-ops: phase=%s players=%d", r.Phase, len(r.Players))
	}

	// HOST_LOCK toggle (Locked == nil).
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}, timer)
	if !r.Locked {
		t.Fatal("expected room locked after toggle")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}, timer)
	if r.Locked {
		t.Fatal("expected room unlocked after second toggle")
	}
}

func TestHandleInboundEmptyQuizAndPlayerAnswerRejections(t *testing.T) {
	emptyRoom := newErrorPathRoom("EMP1", nil)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	emptyRoom.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if emptyRoom.Phase != PhaseLobby {
		t.Fatalf("empty quiz HOST_NEXT should remain LOBBY, got %s", emptyRoom.Phase)
	}

	r := newErrorPathRoom("ACK1", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		{Index: 1, Type: sheets.QuestionTypeText, Prompt: "Q2", AcceptedAnswers: []string{"hello"}, CorrectAnswer: "hello", TimeSec: 15},
	})
	p1, _, _ := r.handleJoinWithCookie("Alice", "")
	p2, _, _ := r.handleJoinWithCookie("Bob", "")
	c1 := &ClientConn{ID: p1.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 32)}
	c2 := &ClientConn{ID: p2.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 32)}
	r.handleRegister(c1)
	r.handleRegister(c2)

	readLastAck := func(c *ClientConn) (bool, string) {
		t.Helper()
		var last []byte
		for {
			select {
			case b, ok := <-c.SendCh:
				if !ok {
					t.Fatal("SendCh closed unexpectedly")
				}
				last = b
			default:
				if last == nil {
					t.Fatal("expected ACK frame")
				}
				var env struct {
					Type     string `json:"type"`
					Accepted bool   `json:"accepted"`
					Reason   string `json:"reason"`
				}
				if err := json.Unmarshal(last, &env); err != nil {
					t.Fatalf("unmarshal ack: %v", err)
				}
				if env.Type != "ANSWER_ACK" {
					t.Fatalf("expected ANSWER_ACK, got %s (%s)", env.Type, string(last))
				}
				return env.Accepted, env.Reason
			}
		}
	}

	// Wrong phase (lobby).
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "round_not_active" {
		t.Fatalf("got ok=%v reason=%q, want false/round_not_active", ok, reason)
	}

	// Start with wait_for_read enabled so we hit reading + mismatched ExpectedQuestionIndex.
	r.WaitForRead = true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: intPtr(1)}, timer)
	if !r.Reading {
		t.Fatal("mismatched ExpectedQuestionIndex should keep Reading=true")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5}, timer)

	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "reading" {
		t.Fatalf("got ok=%v reason=%q, want false/reading", ok, reason)
	}

	// Begin timer with matching ExpectedQuestionIndex.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: intPtr(0)}, timer)
	if r.Reading {
		t.Fatal("expected Reading=false after matching HOST_START_TIMER")
	}

	// Wrong question index.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "wrong_question" {
		t.Fatalf("got ok=%v reason=%q, want false/wrong_question", ok, reason)
	}

	// Pause + answer rejection + extend while paused + resume.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5}, timer)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "paused" {
		t.Fatalf("got ok=%v reason=%q, want false/paused", ok, reason)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)

	// Invalid MCQ choice.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 5}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "invalid_choice" {
		t.Fatalf("got ok=%v reason=%q, want false/invalid_choice", ok, reason)
	}

	// Valid answer from p1, then duplicate rejected.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ok, reason := readLastAck(c1); !ok || reason != "" {
		t.Fatalf("got ok=%v reason=%q, want true/empty", ok, reason)
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "already_answered" {
		t.Fatalf("got ok=%v reason=%q, want false/already_answered", ok, reason)
	}

	// Kicking the remaining unanswered connected player (Bob) should trigger reveal.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p2.ID}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected QUESTION_REVEAL after kicking last unanswered player, got %s", r.Phase)
	}

	// Override with unknown player and player without answer are safe no-ops.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: "nope", Correct: boolPtr(false)}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.ID, Correct: boolPtr(false)}, timer)

	// Goto open text question, verify empty answer rejected and deadline_passed rejected.
	r.WaitForRead = false
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "   "}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "empty_answer" {
		t.Fatalf("got ok=%v reason=%q, want false/empty_answer", ok, reason)
	}
	r.QDeadline = time.Now().UTC().Add(-time.Second)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "hello"}, timer)
	if ok, reason := readLastAck(c1); ok || reason != "deadline_passed" {
		t.Fatalf("got ok=%v reason=%q, want false/deadline_passed", ok, reason)
	}
}

func TestHandleJoinWithCookieEdgeCasesAndClosedHub(t *testing.T) {
	r := newErrorPathRoom("JEC1", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
	})
	r.SetMaxPlayers(1)

	p1, reclaimed, err := r.handleJoinWithCookie("Élodie", "")
	if err != nil || reclaimed {
		t.Fatalf("join Élodie: reclaimed=%v err=%v", reclaimed, err)
	}
	c1 := &ClientConn{ID: p1.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 8)}
	r.handleRegister(c1)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	r.handleUnregister(c1, timer)

	// Empty name without cookie fails.
	if _, _, err := r.handleJoinWithCookie("   ", ""); !errors.Is(err, ErrEmptyNickname) {
		t.Fatalf("expected ErrEmptyNickname, got %v", err)
	}

	// Room full rejects a second distinct player.
	if _, _, err := r.handleJoinWithCookie("Bob", ""); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("expected ErrRoomFull, got %v", err)
	}

	// Accent-folded offline nickname reclaim succeeds when unlocked.
	reclaimedP, reclaimed, err := r.handleJoinWithCookie("elodie", "")
	if err != nil || !reclaimed || reclaimedP.ID != p1.ID {
		t.Fatalf("expected accent-folded reclaim of %s, got id=%s reclaimed=%v err=%v", p1.ID, reclaimedP.ID, reclaimed, err)
	}

	// Locked room rejects cookieless join and mismatched-name cookie, allows matching cookie.
	r.Locked = true
	if _, _, err := r.handleJoinWithCookie("elodie", ""); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for cookieless join, got %v", err)
	}
	if _, _, err := r.handleJoinWithCookie("OtherName", p1.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for mismatched cookie name, got %v", err)
	}
	if got, ok, err := r.handleJoinWithCookie("", p1.ID); err != nil || !ok || got.ID != p1.ID {
		t.Fatalf("expected valid cookie reclaim in locked room, got id=%s ok=%v err=%v", got.ID, ok, err)
	}

	// Kicked cookie cannot reclaim.
	r.kickedIDs[p1.ID] = struct{}{}
	if _, _, err := r.handleJoinWithCookie("Élodie", p1.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected kicked cookie denied, got %v", err)
	}

	// PhasePodium returns ErrRoomEnded.
	r.Phase = PhasePodium
	if _, _, err := r.handleJoinWithCookie("Anyone", ""); !errors.Is(err, ErrRoomEnded) {
		t.Fatalf("expected ErrRoomEnded, got %v", err)
	}

	// Hub.CreateRoom after Close returns ErrRoomClosed.
	h := NewHub(time.Minute, time.Minute)
	h.Close()
	if _, err := h.CreateRoom(r.Quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("expected ErrRoomClosed on closed hub, got %v", err)
	}

	// ConfigureRoom before Start applies synchronously.
	r2 := newErrorPathRoom("CFG1", r.Quiz.Questions)
	wfr := true
	pc := 2
	if err := r2.ConfigureRoom(context.Background(), &wfr, &pc, "fr"); err != nil {
		t.Fatalf("pre-start ConfigureRoom failed: %v", err)
	}
	if !r2.WaitForRead || len(r2.Quiz.Questions) != 3 {
		t.Fatalf("unexpected pre-start config: wfr=%v questions=%d", r2.WaitForRead, len(r2.Quiz.Questions))
	}
}
