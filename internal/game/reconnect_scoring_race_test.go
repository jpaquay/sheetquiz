package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func drainLastAck(t *testing.T, ch <-chan []byte) AnswerAckMsg {
	t.Helper()
	var ack AnswerAckMsg
	var found bool
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				if !found {
					t.Fatal("SendCh closed before ANSWER_ACK")
				}
				return ack
			}
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &probe); err == nil && probe.Type == "ANSWER_ACK" {
				if err := json.Unmarshal(raw, &ack); err != nil {
					t.Fatalf("unmarshal ANSWER_ACK: %v", err)
				}
				found = true
			}
		default:
			if !found {
				t.Fatal("expected ANSWER_ACK frame")
			}
			return ack
		}
	}
}

func TestPlayerAnswerDuplicateLateWindowAndScoringBounds(t *testing.T) {
	t.Run("non-finite multipliers are ignored safely", func(t *testing.T) {
		for _, mult := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2, 1} {
			if got := applyPointsMultiplier(1000, mult); got != 1000 {
				t.Fatalf("applyPointsMultiplier(1000, %v) = %d, want 1000", mult, got)
			}
		}
		if got := applyPointsMultiplier(750, 2); got != 1500 {
			t.Fatalf("applyPointsMultiplier(750, 2) = %d, want 1500", got)
		}
	})

	t.Run("late window, duplicate immutability, invalid retry, and extended timer bounds", func(t *testing.T) {
		quiz := &sheets.QuizSpec{
			Title:          "Scoring Bounds",
			DefaultTimeSec: 10,
			ScoringMode:    "speed",
			Questions: []sheets.QuestionSpec{
				{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 10},
				{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10, PointsMultiplier: 2},
				{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Q2", AcceptedAnswers: []string{"alpha"}, CorrectAnswer: "alpha", TimeSec: 10},
			},
		}
		r := NewRoom("BND001", quiz)
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		p1, _, err := r.handleJoinWithCookie("PlayerOne", "")
		if err != nil {
			t.Fatalf("join p1: %v", err)
		}
		p2, _, err := r.handleJoinWithCookie("PlayerTwo", "")
		if err != nil {
			t.Fatalf("join p2: %v", err)
		}
		c1 := &ClientConn{ID: p1.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 64)}
		c2 := &ClientConn{ID: p2.ID, Conn: &websocket.Conn{}, SendCh: make(chan []byte, 64)}
		r.handleRegister(c1)
		r.handleRegister(c2)

		// Start Q0.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		if r.Phase != PhaseQuestionActive || r.QIndex != 0 {
			t.Fatalf("expected active Q0, got phase=%s q=%d", r.Phase, r.QIndex)
		}

		// Out-of-range QIndex while active returns round_not_active rather than panicking.
		savedQIndex := r.QIndex
		r.QIndex = 99
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 99, Choice: 1}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "round_not_active" {
			t.Fatalf("out-of-range QIndex ack = %+v, want round_not_active", ack)
		}
		r.QIndex = savedQIndex

		// Invalid choice does NOT consume the attempt; valid retry before deadline succeeds.
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: -1}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "invalid_choice" {
			t.Fatalf("invalid choice ack = %+v, want invalid_choice", ack)
		}
		if _, exists := r.Players[p1.ID].Answers[0]; exists {
			t.Fatal("invalid choice must not record an answer")
		}

		// Simulate elapsed > 2x duration (e.g. after HOST_EXTEND_TIMER): speed score must clamp at 500.
		r.QStart = time.Now().UTC().Add(-25 * time.Second)
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		if ack := drainLastAck(t, c1.SendCh); !ack.Accepted || ack.Choice != 1 {
			t.Fatalf("valid retry ack = %+v, want accepted choice 1", ack)
		}
		recorded := r.Players[p1.ID].Answers[0]
		if !recorded.Correct || recorded.Points != 500 {
			t.Fatalf("extended-elapsed speed answer = %+v, want correct=true points=500", recorded)
		}

		// Duplicate submission before deadline and after deadline both return already_answered
		// without mutating the original answer.
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "already_answered" {
			t.Fatalf("duplicate before deadline ack = %+v, want already_answered", ack)
		}
		r.QDeadline = time.Now().UTC().Add(-time.Millisecond)
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "already_answered" {
			t.Fatalf("duplicate after deadline ack = %+v, want already_answered", ack)
		}
		if after := r.Players[p1.ID].Answers[0]; after != recorded {
			t.Fatalf("duplicate submission mutated recorded answer: got %+v, want %+v", after, recorded)
		}

		// Unanswered player submitting 1ms past QDeadline receives deadline_passed and records nothing.
		r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		if ack := drainLastAck(t, c2.SendCh); ack.Accepted || ack.Reason != "deadline_passed" {
			t.Fatalf("late answer ack = %+v, want deadline_passed", ack)
		}
		if _, exists := r.Players[p2.ID].Answers[0]; exists {
			t.Fatal("late answer must not be recorded")
		}

		// Host advances to reveal; p1 has 500 pts, p2 has 0 pts.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected QUESTION_REVEAL, got %s", r.Phase)
		}
		if r.Players[p1.ID].Score != 500 || r.Players[p2.ID].Score != 0 {
			t.Fatalf("unexpected Q0 scores: p1=%d p2=%d", r.Players[p1.ID].Score, r.Players[p2.ID].Score)
		}

		// Move to Q1 (2x multiplier) with negative clock skew (QStart in future): elapsed clamps to 0.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
		r.QStart = time.Now().UTC().Add(5 * time.Second)
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
		if ack := drainLastAck(t, c1.SendCh); !ack.Accepted {
			t.Fatalf("Q1 p1 ack = %+v, want accepted", ack)
		}
		// Streak 2 => (1000 + 100) * 2 = 2200.
		if ans := r.Players[p1.ID].Answers[1]; ans.ResponseMs != 0 || ans.Points != 2200 {
			t.Fatalf("Q1 future-QStart answer = %+v, want ResponseMs=0 Points=2200", ans)
		}

		// Host extends expired deadline on Q1; p2 can then answer within extended window.
		r.QDeadline = time.Now().UTC().Add(-time.Second)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5}, timer)
		r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
		if ack := drainLastAck(t, c2.SendCh); !ack.Accepted {
			t.Fatalf("Q1 p2 extended-window ack = %+v, want accepted", ack)
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected auto-reveal after both answered Q1, got %s", r.Phase)
		}

		// Move to Q2 (open text): pause rejects answer, resume accepts, empty text does not consume attempt.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "alpha"}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "paused" {
			t.Fatalf("paused ack = %+v, want paused", ack)
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "   "}, timer)
		if ack := drainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "empty_answer" {
			t.Fatalf("empty text ack = %+v, want empty_answer", ack)
		}
		r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "ALPHA"}, timer)
		if ack := drainLastAck(t, c1.SendCh); !ack.Accepted || ack.Text != "ALPHA" {
			t.Fatalf("Q2 valid text ack = %+v, want accepted ALPHA", ack)
		}
	})
}

func TestHostKickAndAdvanceConcurrentRaceDeterministic(t *testing.T) {
	const rounds = 6
	for round := range rounds {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)

		quiz := &sheets.QuizSpec{
			Title:          "Kick Advance Race",
			DefaultTimeSec: 15,
			ScoringMode:    "speed",
			Questions: []sheets.QuestionSpec{
				{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 15},
				{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 2, TimeSec: 15, PointsMultiplier: 2},
			},
		}
		room := NewRoom(fmt.Sprintf("KAR%03d", round), quiz)
		wfr := true
		if err := room.ConfigureRoom(ctx, &wfr, nil, "en"); err != nil {
			cancel()
			t.Fatalf("round %d ConfigureRoom: %v", round, err)
		}
		room.Start(ctx)

		hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 256)}
		if !room.Register(hostConn) {
			room.Stop()
			cancel()
			t.Fatalf("round %d host register failed", round)
		}
		go func() {
			for range hostConn.SendCh {
			}
		}()

		const numPlayers = 12
		players := make([]PlayerState, numPlayers)
		kicked := make([]PlayerState, 0, numPlayers/3)
		for i := range numPlayers {
			p, err := room.JoinPlayer(ctx, fmt.Sprintf("Racer_%02d", i))
			if err != nil {
				room.Stop()
				cancel()
				t.Fatalf("round %d JoinPlayer %d: %v", round, i, err)
			}
			players[i] = p
			if i%3 == 0 {
				kicked = append(kicked, p)
			}
			conn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
			if !room.Register(conn) {
				room.Stop()
				cancel()
				t.Fatalf("round %d Register %d failed", round, i)
			}
			go func(ch <-chan []byte) {
				for range ch {
				}
			}(conn.SendCh)
		}

		// Enter Q0 (starts in Reading state because WaitForRead=true).
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

		var wg sync.WaitGroup
		var hostOpsDone atomic.Bool

		// Host goroutine: send stale HOST_START_TIMER(1), valid HOST_START_TIMER(0), kicks, pause toggle, and advances.
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer hostOpsDone.Store(true)
			staleIdx := 1
			validIdx := 0
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &staleIdx})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &validIdx})
			for _, kp := range kicked {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: kp.PublicID})
			}
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &staleIdx})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
		}()

		// Player goroutines: concurrently submit answers, duplicates, wrong question indices, and reconnect attempts.
		for i := range numPlayers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				p := players[idx]
				for qIdx := range 2 {
					room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: qIdx, Choice: (qIdx + 1) % 3})
					room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: qIdx, Choice: 0})
					room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 99, Choice: 0})
				}
				if idx%3 == 0 {
					// Kicked players attempt to reconnect and query session concurrently.
					c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
					room.Register(c)
					for range c.SendCh {
					}
					_, _, _ = room.PlayerSession(ctx, p.ID)
				}
			}(i)
		}

		wg.Wait()
		if !hostOpsDone.Load() {
			room.Stop()
			cancel()
			t.Fatalf("round %d host ops incomplete", round)
		}

		// Lock room so kicked players cannot rejoin as fresh seats either; verify deterministic invariants.
		locked := true
		room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked})

		info, err := room.Info(ctx)
		if err != nil {
			room.Stop()
			cancel()
			t.Fatalf("round %d Info: %v", round, err)
		}
		if info.Phase != PhasePodium {
			room.Stop()
			cancel()
			t.Fatalf("round %d final phase = %s, want PODIUM", round, info.Phase)
		}

		standings, err := room.Standings(ctx)
		if err != nil {
			room.Stop()
			cancel()
			t.Fatalf("round %d Standings: %v", round, err)
		}

		wantSurvivors := numPlayers - len(kicked)
		if len(standings) != wantSurvivors {
			room.Stop()
			cancel()
			t.Fatalf("round %d standings len = %d, want %d", round, len(standings), wantSurvivors)
		}

		kickedNames := make(map[string]struct{}, len(kicked))
		for _, kp := range kicked {
			kickedNames[kp.Name] = struct{}{}
			if _, ok, err := room.PlayerSession(ctx, kp.ID); err != nil || ok {
				room.Stop()
				cancel()
				t.Fatalf("round %d kicked player %s session ok=%v err=%v", round, kp.Name, ok, err)
			}
			if _, _, err := room.JoinOrReclaimPlayer(ctx, kp.Name, kp.ID); !errors.Is(err, ErrRoomEnded) {
				room.Stop()
				cancel()
				t.Fatalf("round %d kicked player %s reclaim err=%v, want ErrRoomEnded", round, kp.Name, err)
			}
		}

		// Max possible score across Q0 (1x, max 1000) + Q1 (2x, streak 2 => 1100*2 = 2200) = 3200.
		for _, st := range standings {
			if _, isKicked := kickedNames[st.Name]; isKicked {
				room.Stop()
				cancel()
				t.Fatalf("round %d kicked player %s leaked into standings", round, st.Name)
			}
			if st.Score < 0 || st.Score > 3200 {
				room.Stop()
				cancel()
				t.Fatalf("round %d player %s score %d out of bounds [0, 3200]", round, st.Name, st.Score)
			}
		}

		room.Stop()
		cancel()
	}
}
