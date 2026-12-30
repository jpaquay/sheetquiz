package game

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

// stressClient wraps a ClientConn with a dedicated reader goroutine that fans
// outbound JSON frames into typed buffered channels for deterministic waiting.
type stressClient struct {
	conn     *ClientConn
	syncCh   chan StateSyncMsg
	ackCh    chan AnswerAckMsg
	revealCh chan RevealMsg
	countCh  chan AnswerCountMsg
	kickedCh chan string
	doneCh   chan struct{}
}

func newStressClient(t *testing.T, id string, isHost bool) *stressClient {
	t.Helper()
	sc := &stressClient{
		conn: &ClientConn{
			ID:     id,
			IsHost: isHost,
			Conn:   new(websocket.Conn),
			SendCh: make(chan []byte, 256),
		},
		syncCh:   make(chan StateSyncMsg, 128),
		ackCh:    make(chan AnswerAckMsg, 128),
		revealCh: make(chan RevealMsg, 32),
		countCh:  make(chan AnswerCountMsg, 128),
		kickedCh: make(chan string, 4),
		doneCh:   make(chan struct{}),
	}
	go func() {
		defer close(sc.doneCh)
		for raw := range sc.conn.SendCh {
			var probe struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &probe); err != nil {
				continue
			}
			switch probe.Type {
			case "STATE_SYNC":
				var msg StateSyncMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					select {
					case sc.syncCh <- msg:
					default:
						// Evict oldest to keep latest state if burst exceeds buffer.
						select {
						case <-sc.syncCh:
						default:
						}
						sc.syncCh <- msg
					}
				}
			case "ANSWER_ACK":
				var msg AnswerAckMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					sc.ackCh <- msg
				}
			case "REVEAL":
				var msg RevealMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					sc.revealCh <- msg
				}
			case "ANSWER_COUNT":
				var msg AnswerCountMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					select {
					case sc.countCh <- msg:
					default:
					}
				}
			case "KICKED":
				select {
				case sc.kickedCh <- probe.Reason:
				default:
				}
			}
		}
	}()
	return sc
}

func (sc *stressClient) waitSync(t *testing.T, ctx context.Context, pred func(StateSyncMsg) bool, desc string) StateSyncMsg {
	t.Helper()
	for {
		select {
		case msg := <-sc.syncCh:
			if pred(msg) {
				return msg
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for STATE_SYNC (%s): %v", desc, ctx.Err())
		}
	}
}

func (sc *stressClient) waitAck(t *testing.T, ctx context.Context) AnswerAckMsg {
	t.Helper()
	select {
	case msg := <-sc.ackCh:
		return msg
	case <-ctx.Done():
		t.Fatalf("timed out waiting for ANSWER_ACK: %v", ctx.Err())
		return AnswerAckMsg{}
	}
}

func (sc *stressClient) waitReveal(t *testing.T, ctx context.Context) RevealMsg {
	t.Helper()
	select {
	case msg := <-sc.revealCh:
		return msg
	case <-ctx.Done():
		t.Fatalf("timed out waiting for REVEAL: %v", ctx.Err())
		return RevealMsg{}
	}
}

func assertNoSpoilers(t *testing.T, msg StateSyncMsg, contextDesc string) {
	t.Helper()
	if msg.Question == nil {
		return
	}
	if msg.Question.CorrectIndex != nil {
		t.Fatalf("%s: spoiler leaked correct_index=%d during %s", contextDesc, *msg.Question.CorrectIndex, msg.Phase)
	}
	if msg.Question.CorrectAnswer != "" {
		t.Fatalf("%s: spoiler leaked correct_answer=%q during %s", contextDesc, msg.Question.CorrectAnswer, msg.Phase)
	}
	if msg.Question.Explanation != "" {
		t.Fatalf("%s: spoiler leaked explanation during %s", contextDesc, msg.Phase)
	}
}

func newDeterministicStressQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "deterministic-stress-quiz",
		Title:          "Deterministic Stress Quiz",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "MCQ Q0",
				Options:      []string{"A", "B", "C"},
				CorrectIndex: 1,
				Explanation:  "B is right",
				TimeSec:      30,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Text Q1",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"Alpha", "alpha"},
				CorrectAnswer:   "Alpha",
				Explanation:     "Alpha is right",
				TimeSec:         30,
			},
			{
				Index:            2,
				Type:             sheets.QuestionTypeNumber,
				Prompt:           "Number Q2",
				CorrectIndex:     -1,
				AcceptedAnswers:  []string{"100"},
				CorrectAnswer:    "100",
				Tolerance:        0.5,
				PointsMultiplier: 2.0,
				TimeSec:          30,
			},
			{
				Index:        3,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Practice Q3",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				Practice:     true,
				TimeSec:      30,
			},
		},
	}
}

// TestRoomDeterministicDuplicateSubmissionAndAckContract verifies every
// PLAYER_ANSWER acceptance and rejection contract across MCQ, Text, and Number
// rounds using explicit channel/ack synchronization (no sleeps).
func TestRoomDeterministicDuplicateSubmissionAndAckContract(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("ACK001", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	p1, err := room.JoinPlayer(ctx, "StressP1")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "StressP2")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	c1 := newStressClient(t, p1.ID, false)
	c2 := newStressClient(t, p2.ID, false)
	if !room.Register(c1.conn) || !room.Register(c2.conn) {
		t.Fatal("failed to register players")
	}
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "p1 lobby")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "p2 lobby")

	// Reject answer while still in LOBBY.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "round_not_active" {
		t.Fatalf("expected round_not_active in LOBBY, got %+v", ack)
	}

	// Enable reading mode so we can deterministically verify "reading" rejection.
	waitForRead := true
	if err := room.ConfigureRoom(ctx, &waitForRead, nil, "en"); err != nil {
		t.Fatalf("ConfigureRoom: %v", err)
	}

	// Start Question 0 in reading mode.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	syncReading := c1.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && m.Reading
	}, "q0 reading")
	assertNoSpoilers(t, syncReading, "p1 q0 reading")

	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "reading" {
		t.Fatalf("expected reading ack, got %+v", ack)
	}

	// Host starts timer with wrong ExpectedQuestionIndex (must be ignored).
	wrongIdx := 99
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx})
	// Host starts timer with matching ExpectedQuestionIndex.
	rightIdx := 0
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && !m.Reading && !m.Paused
	}, "q0 active timer")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && !m.Reading && !m.Paused
	}, "p2 q0 active timer")

	// Reject wrong_question and invalid_choice.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "wrong_question" {
		t.Fatalf("expected wrong_question ack, got %+v", ack)
	}
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: -1})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "invalid_choice" {
		t.Fatalf("expected invalid_choice (-1) ack, got %+v", ack)
	}
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 3})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "invalid_choice" {
		t.Fatalf("expected invalid_choice (3) ack, got %+v", ack)
	}

	// Pause and verify paused rejection.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.Paused }, "q0 paused")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "paused" {
		t.Fatalf("expected paused ack, got %+v", ack)
	}

	// Resume.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && !m.Paused }, "q0 resumed")

	// Fire a concurrent burst of duplicate MCQ submissions from p1 with mixed choices.
	// Exactly one must be accepted and the rest must return already_answered.
	const dupBurst = 16
	var wg sync.WaitGroup
	wg.Add(dupBurst)
	for i := 0; i < dupBurst; i++ {
		go func(idx int) {
			defer wg.Done()
			room.SendInbound(InboundMsg{
				PlayerID:      p1.ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        idx % 3,
			})
		}(i)
	}
	wg.Wait()

	acceptedCount := 0
	alreadyCount := 0
	var acceptedChoice int
	for i := 0; i < dupBurst; i++ {
		ack := c1.waitAck(t, ctx)
		if ack.Accepted {
			acceptedCount++
			acceptedChoice = ack.Choice
		} else if ack.Reason == "already_answered" {
			alreadyCount++
		} else {
			t.Fatalf("unexpected dup burst ack: %+v", ack)
		}
	}
	if acceptedCount != 1 || alreadyCount != dupBurst-1 {
		t.Fatalf("expected 1 accepted + %d already_answered, got accepted=%d already=%d", dupBurst-1, acceptedCount, alreadyCount)
	}

	// Host sending PLAYER_ANSWER must be ignored cleanly (no ack, no reveal).
	room.SendInbound(InboundMsg{IsHost: true, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})

	// p2 submits wrong choice (0), triggering automatic reveal since both connected players answered.
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	if ack := c2.waitAck(t, ctx); !ack.Accepted || ack.Choice != 0 {
		t.Fatalf("expected p2 accepted choice 0, got %+v", ack)
	}

	rev0 := host.waitReveal(t, ctx)
	if rev0.QuestionStats == nil || rev0.QuestionStats.AnsweredCount != 2 {
		t.Fatalf("expected AnsweredCount=2 on Q0 reveal, got %+v", rev0.QuestionStats)
	}
	expectedP1Correct := 0
	if acceptedChoice == 1 {
		expectedP1Correct = 1
	}
	if rev0.QuestionStats.CorrectCount != expectedP1Correct {
		t.Fatalf("expected CorrectCount=%d on Q0 reveal, got %d", expectedP1Correct, rev0.QuestionStats.CorrectCount)
	}

	// Submitting after reveal returns round_not_active.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "round_not_active" {
		t.Fatalf("expected round_not_active after reveal, got %+v", ack)
	}

	// Disable waitForRead for Q1 (Text) and Q2 (Number).
	waitForRead = false
	if err := room.ConfigureRoom(ctx, &waitForRead, nil, "en"); err != nil {
		t.Fatalf("ConfigureRoom disable waitForRead: %v", err)
	}

	// Advance: Q0 reveal -> Leaderboard -> Q1 (Text).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard }, "leaderboard after Q0")
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 && !m.Reading }, "q1 active")

	// Empty text answer rejected.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "   \t  "})
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "empty_answer" {
		t.Fatalf("expected empty_answer ack, got %+v", ack)
	}

	// p1 submits valid text answer + immediate duplicate.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "ALPHA"})
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "wrong"})
	if ack := c1.waitAck(t, ctx); !ack.Accepted || ack.Text != "ALPHA" {
		t.Fatalf("expected first Q1 ack accepted ALPHA, got %+v", ack)
	}
	if ack := c1.waitAck(t, ctx); ack.Accepted || ack.Reason != "already_answered" {
		t.Fatalf("expected second Q1 ack already_answered, got %+v", ack)
	}

	// p2 submits wrong text answer -> reveal.
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "Beta"})
	c2.waitAck(t, ctx)
	rev1 := host.waitReveal(t, ctx)
	if rev1.QuestionStats == nil || rev1.QuestionStats.CorrectCount != 1 || rev1.QuestionStats.AccuracyPct != 50 {
		t.Fatalf("unexpected Q1 stats: %+v", rev1.QuestionStats)
	}

	// Advance: Q1 reveal -> Leaderboard -> Q2 (Number, 2x multiplier).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard }, "leaderboard after Q1")
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 2 && !m.Reading }, "q2 active")

	// p1 answers within tolerance (100.4 vs 100 tol 0.5), p2 misses (101).
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "100.4"})
	if ack := c1.waitAck(t, ctx); !ack.Accepted || ack.Text != "100.4" {
		t.Fatalf("expected p1 Q2 accepted, got %+v", ack)
	}
	room.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "101"})
	c2.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	// Verify exact deterministic scores for standard mode.
	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings: %v", err)
	}
	scoreByName := make(map[string]int, len(standings))
	for _, s := range standings {
		scoreByName[s.Name] = s.Score
	}
	// Q1 = 1000 (+100 streak if Q0 was right), Q2 = 2 * (1000 + streakBonus).
	expectedP1 := 1000 + 2000 // Q1=1000 (streak 1), Q2=2*1100=2200 (streak 2)
	if expectedP1Correct == 1 {
		expectedP1 = 1000 + 1100 + 2*1200 // Q0=1000, Q1=1100, Q2=2400 = 4500
	} else {
		expectedP1 = 1000 + 2*1100 // Q1=1000, Q2=2200 = 3200
	}
	if scoreByName["StressP1"] != expectedP1 {
		t.Fatalf("expected StressP1 score=%d (q0Correct=%d), got %d", expectedP1, expectedP1Correct, scoreByName["StressP1"])
	}
	if scoreByName["StressP2"] != 0 {
		t.Fatalf("expected StressP2 score=0, got %d", scoreByName["StressP2"])
	}
}

// TestRoomConcurrentReconnectMultiTabAndStaleConnStress validates multi-tab
// reconnect invariants under explicit channel synchronization:
// - reconnecting after answering preserves self.has_answered and hides spoilers
// - closing a stale tab while a newer tab remains connected keeps player connected
// - closing the last remaining tab of an unanswered player triggers automatic reveal
func TestRoomConcurrentReconnectMultiTabAndStaleConnStress(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RECN01", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	p1, err := room.JoinPlayer(ctx, "ReconnA")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "ReconnB")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	c1Old := newStressClient(t, p1.ID, false)
	c2 := newStressClient(t, p2.ID, false)
	if !room.Register(c1Old.conn) || !room.Register(c2.conn) {
		t.Fatal("failed to register initial clients")
	}
	c1Old.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c1Old lobby")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c2 lobby")

	// Start Question 0.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	c1Old.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "c1Old q0")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "c2 q0")

	// p1 answers Q0.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1Old.waitAck(t, ctx); !ack.Accepted || ack.Choice != 1 {
		t.Fatalf("expected p1 accepted choice 1, got %+v", ack)
	}

	// Open second tab for p1, verify reconnect state sync, then close stale tab.
	c1New := newStressClient(t, p1.ID, false)
	if !room.Register(c1New.conn) {
		t.Fatal("failed to register c1New")
	}
	reconnSync := c1New.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "c1New q0")
	assertNoSpoilers(t, reconnSync, "c1New reconnect q0")
	if reconnSync.Self == nil || !reconnSync.Self.HasAnswered || reconnSync.Self.LastChoice != 1 {
		t.Fatalf("expected reconnect self.has_answered=true last_choice=1, got %+v", reconnSync.Self)
	}

	// Duplicate answer on new tab must still be rejected with already_answered.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	if ack := c1New.waitAck(t, ctx); ack.Accepted || ack.Reason != "already_answered" {
		t.Fatalf("expected already_answered on reconnected tab, got %+v", ack)
	}

	// Close stale tab; p1 must remain connected and round must stay active (p2 hasn't answered).
	room.Unregister(c1Old.conn)
	// Synchronize with actor via Standings() after Unregister completes; both players must remain Connected.
	stAfterClose, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings after stale tab close: %v", err)
	}
	if len(stAfterClose) != 2 {
		t.Fatalf("expected 2 players after stale tab close, got %d", len(stAfterClose))
	}
	for _, s := range stAfterClose {
		if !s.Connected {
			t.Fatalf("expected %s to remain connected after stale tab close, got %+v", s.Name, s)
		}
	}
	qSnap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil || qSnap.Revealed {
		t.Fatalf("expected Q0 still active (unrevealed) after stale tab close, got snap=%+v err=%v", qSnap, err)
	}

	// Rapidly churn additional reconnects for p1 concurrently while p2 remains unanswered.
	const churnCount = 12
	for i := 0; i < churnCount; i++ {
		tab := newStressClient(t, p1.ID, false)
		if !room.Register(tab.conn) {
			t.Fatalf("churn %d register failed", i)
		}
		s := tab.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive }, fmt.Sprintf("churn %d sync", i))
		assertNoSpoilers(t, s, fmt.Sprintf("churn %d", i))
		if s.Self == nil || !s.Self.HasAnswered || s.Self.LastChoice != 1 {
			t.Fatalf("churn %d lost answered state: %+v", i, s.Self)
		}
		room.Unregister(tab.conn)
	}

	// Now disconnect p2 (the only unanswered connected player).
	// Room must automatically transition to QUESTION_REVEAL.
	room.Unregister(c2.conn)
	rev := host.waitReveal(t, ctx)
	if rev.CorrectIndex != 1 {
		t.Fatalf("expected reveal correct_index=1, got %d", rev.CorrectIndex)
	}
	if rev.QuestionStats == nil || rev.QuestionStats.AnsweredCount != 1 || rev.QuestionStats.CorrectCount != 1 {
		t.Fatalf("expected 1 answered / 1 correct on reveal, got %+v", rev.QuestionStats)
	}

	// Verify peer ID redaction in reveal leaderboard.
	for _, entry := range rev.Leaderboard {
		if entry.ID == p1.ID || entry.ID == p2.ID {
			t.Fatalf("internal player ID leaked in reveal leaderboard: %q", entry.ID)
		}
	}
}

// TestRoomScoringStressAcrossOverrideExtendPracticeAndReopen exercises pause,
// extend timer, practice exclusion, host override downstream streak recompute,
// and reopen under concurrent read observers (Standings/Info/QuestionSnapshot).
func TestRoomScoringStressAcrossOverrideExtendPracticeAndReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("SCOR01", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	p1, err := room.JoinPlayer(ctx, "ScoreRunner")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	c1 := newStressClient(t, p1.ID, false)
	if !room.Register(c1.conn) {
		t.Fatal("failed to register player")
	}
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "p1 lobby")

	// Start concurrent read observers verifying no torn reads or negative scores.
	stopObs := make(chan struct{})
	var obsWg sync.WaitGroup
	var obsErrs atomic.Int32
	for i := 0; i < 4; i++ {
		obsWg.Add(1)
		go func() {
			defer obsWg.Done()
			for {
				select {
				case <-stopObs:
					return
				default:
					if standings, err := room.Standings(ctx); err == nil {
						for _, s := range standings {
							if s.Score < 0 || s.Streak < 0 {
								obsErrs.Add(1)
							}
							if s.ID == p1.ID {
								obsErrs.Add(1)
							}
						}
					}
					_, _ = room.Info(ctx)
					_, _ = room.QuestionSnapshot(ctx, 0)
				}
			}
		}()
	}

	// Play Q0 (wrong), Q1 (correct), Q2 (correct, 2x), Q3 (practice, correct).
	// Q0: wrong.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	q0Init := c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "q0 active")
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && m.EndsAtUnixMs > q0Init.EndsAtUnixMs
	}, "q0 extended")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	c1.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	// Q1: correct (streak 1 -> 1000).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 }, "q1 active")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "alpha"})
	c1.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	// Q2: correct (streak 2 -> 2 * 1100 = 2200).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 2 }, "q2 active")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "100"})
	c1.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	// Q3: practice correct (must contribute 0 points and not alter streak).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 3})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 3 }, "q3 practice active")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 3, Choice: 0})
	c1.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	// Before override: score = 0 + 1000 + 2200 = 3200, streak = 2.
	st, err := room.Standings(ctx)
	if err != nil || len(st) != 1 || st[0].Score != 3200 || st[0].Streak != 2 {
		t.Fatalf("unexpected pre-override standings: %+v err=%v", st, err)
	}

	// Override Q0 from wrong -> correct:
	// Q0 = 1000 (streak 1), Q1 = 1100 (streak 2), Q2 = 2*1200 = 2400 (streak 3) => total 4500.
	markCorrect := true
	room.SendInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: st[0].ID, // PublicID from standings
		Correct:        &markCorrect,
	})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return len(m.Players) == 1 && m.Players[0].Score == 4500 && m.Players[0].Streak == 3
	}, "post-override true")

	// Override Q0 back to wrong: must revert cleanly to 3200, streak 2.
	markWrong := false
	room.SendInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: st[0].ID,
		Correct:        &markWrong,
	})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return len(m.Players) == 1 && m.Players[0].Score == 3200 && m.Players[0].Streak == 2
	}, "post-override false")

	// Reopen Q0, submit correct answer: chronological reveal order becomes [Q1, Q2, Q3(practice), Q0],
	// so Q1=1000 (streak 1), Q2=2*1100=2200 (streak 2), Q3=0 (practice), Q0=1200 (streak 3) => total 4400.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "q0 reopened")
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	c1.waitAck(t, ctx)
	host.waitReveal(t, ctx)

	finalStandings, err := room.Standings(ctx)
	if err != nil || len(finalStandings) != 1 || finalStandings[0].Score != 4400 || finalStandings[0].Streak != 3 || finalStandings[0].LastDelta != 1200 {
		t.Fatalf("unexpected post-reopen standings: %+v err=%v", finalStandings, err)
	}

	close(stopObs)
	obsWg.Wait()
	if obsErrs.Load() != 0 {
		t.Fatalf("concurrent observers saw %d invalid/leaked snapshots", obsErrs.Load())
	}
}

// TestRoomProtocolSpoofingStormUnderLifecycle verifies that players flooding
// every host command type concurrently cannot mutate room phase, lock state,
// config, or roster while the real host drives the quiz cleanly to PODIUM.
func TestRoomProtocolSpoofingStormUnderLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	quiz := &sheets.QuizSpec{
		SheetID:        "spoof-storm-quiz",
		Title:          "Spoof Storm Quiz",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Spoof Q0",
				Options:      []string{"One", "Two"},
				CorrectIndex: 1,
				TimeSec:      30,
			},
		},
	}

	room := NewRoom("SPUF01", quiz)
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	const numPlayers = 8
	players := make([]PlayerState, numPlayers)
	clients := make([]*stressClient, numPlayers)
	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Spoofer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
		sc := newStressClient(t, p.ID, false)
		if !room.Register(sc.conn) {
			t.Fatalf("Register %d failed", i)
		}
		sc.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "player lobby")
		clients[i] = sc
	}

	// Each player blasts every host-only command concurrently.
	lockedTrue := true
	waitTrue := true
	correctTrue := true
	practiceOne := 1
	spoofedHostCmds := func(pid, target string) []InboundMsg {
		return []InboundMsg{
			{PlayerID: pid, Type: "HOST_NEXT"},
			{PlayerID: pid, Type: "HOST_START_TIMER"},
			{PlayerID: pid, Type: "HOST_CONFIG", WaitForRead: &waitTrue, PracticeCount: &practiceOne},
			{PlayerID: pid, Type: "HOST_MERGE_PLAYER", SourcePlayerID: pid, TargetPlayerID: target},
			{PlayerID: pid, Type: "HOST_GOTO", QuestionIndex: 0},
			{PlayerID: pid, Type: "HOST_REOPEN", QuestionIndex: 0},
			{PlayerID: pid, Type: "HOST_PHASE", Phase: PhasePodium},
			{PlayerID: pid, Type: "HOST_KICK", TargetPlayerID: target},
			{PlayerID: pid, Type: "HOST_LOCK", Locked: &lockedTrue},
			{PlayerID: pid, Type: "HOST_PAUSE"},
			{PlayerID: pid, Type: "HOST_EXTEND_TIMER", Seconds: 60},
			{PlayerID: pid, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: target, Correct: &correctTrue},
		}
	}

	var wg sync.WaitGroup
	wg.Add(numPlayers)
	for i := 0; i < numPlayers; i++ {
		go func(idx int) {
			defer wg.Done()
			target := players[(idx+1)%numPlayers].ID
			for round := 0; round < 5; round++ {
				for _, cmd := range spoofedHostCmds(players[idx].ID, target) {
					room.SendInbound(cmd)
				}
			}
		}(i)
	}
	wg.Wait()

	// Synchronize with actor via Info() — room must still be unlocked in LOBBY with all 8 players.
	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("Info after spoof storm: %v", err)
	}
	if info.Phase != PhaseLobby || info.Locked || info.PlayerCount != numPlayers || info.QuestionCount != 1 {
		t.Fatalf("spoofed command mutated room state: %+v", info)
	}

	// Real host advances to Q0; all players answer; reveal -> leaderboard -> podium.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	for i := 0; i < numPlayers; i++ {
		clients[i].waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "q0 active")
		room.SendInbound(InboundMsg{PlayerID: players[i].ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
		if ack := clients[i].waitAck(t, ctx); !ack.Accepted {
			t.Fatalf("player %d expected accepted ack, got %+v", i, ack)
		}
	}
	host.waitReveal(t, ctx)

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard }, "leaderboard")

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	podium := host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhasePodium }, "podium")
	if podium.PodiumStats == nil || podium.PodiumStats.TotalQuestionsPlayed != 1 || podium.PodiumStats.AvgAccuracyPct != 100 {
		t.Fatalf("unexpected podium stats: %+v", podium.PodiumStats)
	}
	for _, p := range podium.Leaderboard {
		if p.Score != 1000 || p.Streak != 1 {
			t.Fatalf("unexpected player podium entry: %+v", p)
		}
	}
}
