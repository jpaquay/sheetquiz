package game

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r3GameStoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	stopTimer(t)
	return t
}

func r3GameNewQuiz(scoringMode string, qs []sheets.QuestionSpec) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:          "R3 Scoring Timer Edges",
		DefaultTimeSec: 20,
		ScoringMode:    scoringMode,
		Questions:      qs,
	}
}

func r3GameAddPlayer(r *Room, id, publicID, name string, connected bool) *PlayerState {
	p := &PlayerState{
		ID:               id,
		PublicID:         publicID,
		Name:             name,
		Connected:        connected,
		HasEverConnected: true,
		Answers:          make(map[int]RoundAnswer),
	}
	r.Players[id] = p
	return p
}

func r3GameAttachClient(r *Room, id string, isHost bool, buf int) *ClientConn {
	c := &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, buf),
	}
	r.addClient(c)
	return c
}

func r3GameDrainLastAck(t *testing.T, ch <-chan []byte) AnswerAckMsg {
	t.Helper()
	var (
		last  AnswerAckMsg
		found bool
	)
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				if !found {
					t.Fatal("expected ANSWER_ACK before channel close")
				}
				return last
			}
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &probe); err == nil && probe.Type == "ANSWER_ACK" {
				if err := json.Unmarshal(raw, &last); err != nil {
					t.Fatalf("unmarshal ANSWER_ACK: %v", err)
				}
				found = true
			}
		default:
			if !found {
				t.Fatal("expected ANSWER_ACK in channel")
			}
			return last
		}
	}
}

func TestR3CalculateScoreAndMultiplierBoundaries(t *testing.T) {
	scoreCases := []struct {
		name     string
		mode     string
		elapsed  time.Duration
		duration time.Duration
		streak   int
		want     int
	}{
		{"speed_zero_duration_uses_base_1000", "speed", 5 * time.Second, 0, 1, 1000},
		{"speed_negative_duration_uses_base_1000", "speed", 5 * time.Second, -10 * time.Second, 2, 1100},
		{"speed_negative_elapsed_clamped_zero", "speed", -3 * time.Second, 10 * time.Second, 1, 1000},
		{"speed_exact_zero_elapsed", "speed", 0, 10 * time.Second, 1, 1000},
		{"speed_exact_half_duration", "speed", 5 * time.Second, 10 * time.Second, 1, 750},
		{"speed_exact_full_duration", "speed", 10 * time.Second, 10 * time.Second, 1, 500},
		{"speed_over_double_duration_clamped_500", "speed", 25 * time.Second, 10 * time.Second, 1, 500},
		{"speed_half_away_from_zero_rounding", "speed", 25 * time.Millisecond, time.Second, 1, 988},
		{"speed_streak_0_no_bonus", "speed", 10 * time.Second, 10 * time.Second, 0, 500},
		{"speed_streak_1_no_bonus", "speed", 10 * time.Second, 10 * time.Second, 1, 500},
		{"speed_streak_2_plus_100", "speed", 10 * time.Second, 10 * time.Second, 2, 600},
		{"speed_streak_5_plus_400", "speed", 10 * time.Second, 10 * time.Second, 5, 900},
		{"speed_streak_6_capped_500", "speed", 10 * time.Second, 10 * time.Second, 6, 1000},
		{"speed_streak_99_capped_500", "speed", 10 * time.Second, 10 * time.Second, 99, 1000},
		{"standard_mode_ignores_time", "standard", 99 * time.Second, 10 * time.Second, 3, 1200},
		{"unknown_mode_behaves_like_standard", "custom", 99 * time.Second, 10 * time.Second, 6, 1500},
	}
	for _, tc := range scoreCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.streak); got != tc.want {
				t.Errorf("CalculateScore(%q, %v, %v, %d) = %d, want %d", tc.mode, tc.elapsed, tc.duration, tc.streak, got, tc.want)
			}
		})
	}

	multCases := []struct {
		name string
		pts  int
		mult float64
		want int
	}{
		{"nan_ignored", 750, math.NaN(), 750},
		{"pos_inf_ignored", 750, math.Inf(1), 750},
		{"neg_inf_ignored", 750, math.Inf(-1), 750},
		{"zero_ignored", 750, 0, 750},
		{"negative_ignored", 750, -2.5, 750},
		{"one_unchanged", 750, 1, 750},
		{"half_exact", 750, 0.5, 375},
		{"one_and_half_rounds_up", 1001, 1.5, 1502},
		{"double", 1250, 2.0, 2500},
		{"triple", 500, 3.0, 1500},
	}
	for _, tc := range multCases {
		t.Run("mult_"+tc.name, func(t *testing.T) {
			if got := applyPointsMultiplier(tc.pts, tc.mult); got != tc.want {
				t.Errorf("applyPointsMultiplier(%d, %v) = %d, want %d", tc.pts, tc.mult, got, tc.want)
			}
		})
	}
}

func TestR3CompletedOrderChronologyOverrideAndReopen(t *testing.T) {
	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Practice", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10, Practice: true},
		{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10, PointsMultiplier: 2},
		{Index: 3, Type: sheets.QuestionTypeMCQ, Prompt: "Q3", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
	}
	r := NewRoom("R3CHRN", r3GameNewQuiz("speed", qs))
	p := r3GameAddPlayer(r, "sec-a", "pub-a", "Alice", true)
	r3GameAttachClient(r, p.ID, false, 32)
	for i := range r.QuestionStatuses {
		r.QuestionStatuses[i] = QuestionRevealed
	}

	// Non-linear CompletedOrder with out-of-bounds sentinels and practice in the middle:
	// Chronology is Q2 -> Q1(practice) -> Q0 -> Q3.
	r.CompletedOrder = []int{-1, 2, 1, 0, 99, 3}
	p.Answers = map[int]RoundAnswer{
		2: {Choice: 0, Correct: true, ResponseMs: 0},     // streak 1: 1000 * 2 = 2000
		1: {Choice: 0, Correct: true, ResponseMs: 0},     // practice: 0 pts, keeps streak 1
		0: {Choice: 0, Correct: true, ResponseMs: 5000},  // streak 2: (750 + 100) = 850
		3: {Choice: 0, Correct: true, ResponseMs: 10000}, // streak 3: (500 + 200) = 700
	}
	r.recomputePlayerCompletedPoints(p)
	if p.Answers[2].Points != 2000 || p.Answers[1].Points != 0 || p.Answers[0].Points != 850 || p.Answers[3].Points != 700 {
		t.Fatalf("chronological points got Q2=%d Q1=%d Q0=%d Q3=%d, want 2000/0/850/700",
			p.Answers[2].Points, p.Answers[1].Points, p.Answers[0].Points, p.Answers[3].Points)
	}
	// Remove out-of-bounds sentinels before recomputeAllStats because currentStreak stops on non-practice missing indices.
	r.CompletedOrder = []int{2, 1, 0, 3}
	r.recomputeAllStats()
	if p.Score != 3550 || p.Streak != 3 {
		t.Fatalf("score=%d streak=%d, want 3550/3", p.Score, p.Streak)
	}

	// appendCompletedOrder deduplicates; removeCompletedOrder preserves order.
	r.appendCompletedOrder(0)
	r.CompletedOrder = []int{2, 1, 0, 3}
	r.removeCompletedOrder(1)
	if len(r.CompletedOrder) != 3 || r.CompletedOrder[0] != 2 || r.CompletedOrder[1] != 0 || r.CompletedOrder[2] != 3 {
		t.Fatalf("CompletedOrder after remove=%v, want [2 0 3]", r.CompletedOrder)
	}

	// HOST_OVERRIDE_ANSWER edge no-ops (nil Correct, out-of-bounds, unknown player, unanswered).
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: nil}, r3GameStoppedTimer())
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 99, TargetPlayerID: p.ID, Correct: boolPtr(false)}, r3GameStoppedTimer())
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: "missing", Correct: boolPtr(false)}, r3GameStoppedTimer())
	if p.Score != 3550 {
		t.Fatalf("no-op overrides altered score to %d", p.Score)
	}

	// Flipping Q1 (practice) changes nothing.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: p.ID, Correct: boolPtr(false)}, r3GameStoppedTimer())
	if p.Score != 3550 || p.Streak != 3 {
		t.Fatalf("practice override altered score=%d streak=%d, want 3550/3", p.Score, p.Streak)
	}

	// Flipping Q0 (middle scored question) to wrong resets Q0=0 and drops Q3 to streak 1 (500).
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: boolPtr(false)}, r3GameStoppedTimer())
	if p.Answers[0].Points != 0 || p.Answers[3].Points != 500 || p.Score != 2500 || p.Streak != 1 {
		t.Fatalf("after override Q0=false: Q0=%d Q3=%d score=%d streak=%d, want 0/500/2500/1",
			p.Answers[0].Points, p.Answers[3].Points, p.Score, p.Streak)
	}

	// Flipping Q0 back to true restores original points.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: boolPtr(true)}, r3GameStoppedTimer())
	if p.Score != 3550 || p.Streak != 3 {
		t.Fatalf("after override Q0=true: score=%d streak=%d, want 3550/3", p.Score, p.Streak)
	}

	// HOST_REOPEN removes Q2 from CompletedOrder, clears answers for Q2, and moves Q2 to end on re-reveal.
	timer := r3GameStoppedTimer()
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 2}, timer)
	if r.Phase != PhaseQuestionActive || r.QIndex != 2 {
		t.Fatalf("after reopen phase=%s qIdx=%d, want QUESTION_ACTIVE/2", r.Phase, r.QIndex)
	}
	if _, exists := p.Answers[2]; exists {
		t.Fatal("expected Q2 answer cleared on HOST_REOPEN")
	}
	if len(r.CompletedOrder) != 2 || r.CompletedOrder[0] != 0 || r.CompletedOrder[1] != 3 {
		t.Fatalf("CompletedOrder after reopen=%v, want [0 3]", r.CompletedOrder)
	}

	// Re-answering Q2 and auto-revealing appends Q2 to the END (streak 3 on Q2 with 2x multiplier).
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Choice: 0}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after lone connected player answered, got %s", r.Phase)
	}
	if len(r.CompletedOrder) != 3 || r.CompletedOrder[2] != 2 {
		t.Fatalf("CompletedOrder after re-reveal=%v, want [0 3 2]", r.CompletedOrder)
	}
	if p.Streak != 3 {
		t.Fatalf("streak after re-reveal=%d, want 3", p.Streak)
	}

	// Scored progress excludes practice question (3 scored questions, all revealed).
	st, sc := r.scoredProgressCounts()
	if st != 3 || sc != 3 {
		t.Fatalf("scoredProgressCounts() = (%d, %d), want (3, 3)", st, sc)
	}
}

func TestR3TimerStateMachineReadPauseExtendAndAnswerGuards(t *testing.T) {
	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "MCQ", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 20},
		{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "Num", AcceptedAnswers: []string{"-3.5"}, Tolerance: math.NaN(), TimeSec: 20},
		{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Text", AcceptedAnswers: []string{"café"}, TimeSec: 20},
	}
	r := NewRoom("R3TMR1", r3GameNewQuiz("speed", qs))
	r.WaitForRead = true
	p1 := r3GameAddPlayer(r, "sec-1", "pub-1", "Alice", true)
	p2 := r3GameAddPlayer(r, "sec-2", "pub-2", "Bob", true)
	c1 := r3GameAttachClient(r, p1.ID, false, 64)
	r3GameAttachClient(r, p2.ID, false, 64)
	timer := r3GameStoppedTimer()
	defer stopTimer(timer)

	// Start Q0 in reading mode.
	r.startQuestion(timer, false)
	if !r.Reading || !r.QStart.IsZero() || !r.QDeadline.IsZero() || r.readingDuration != 20*time.Second {
		t.Fatalf("unexpected reading start state: reading=%v dur=%v start=%v deadline=%v",
			r.Reading, r.readingDuration, r.QStart, r.QDeadline)
	}

	// Answer rejected during reading mode.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "reading" {
		t.Fatalf("reading ack = %+v, want rejected reason=reading", ack)
	}

	// HOST_PAUSE during reading mode is ignored.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("HOST_PAUSE must be ignored while reading")
	}

	// HOST_EXTEND_TIMER bounds during reading mode: <=0 and >300 ignored, 300 clamps at 15m.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
	if r.readingDuration != 20*time.Second {
		t.Fatalf("invalid extend changed readingDuration to %v", r.readingDuration)
	}
	for range 4 {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	}
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("readingDuration=%v, want clamped %v", r.readingDuration, maxQuestionRemaining)
	}

	// HOST_START_TIMER with wrong ExpectedQuestionIndex is ignored.
	wrongIdx := 1
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx}, timer)
	if !r.Reading {
		t.Fatal("HOST_START_TIMER with wrong ExpectedQuestionIndex should be ignored")
	}
	rightIdx := 0
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx}, timer)
	if r.Reading || r.readingDuration != 0 {
		t.Fatalf("HOST_START_TIMER failed to exit reading: reading=%v dur=%v", r.Reading, r.readingDuration)
	}

	// HOST_PAUSE -> reject answer with "paused" -> HOST_EXTEND_TIMER clamps pausedRemaining -> resume.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.Paused {
		t.Fatal("expected Paused=true")
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "paused" {
		t.Fatalf("paused ack = %+v, want rejected reason=paused", ack)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	if r.pausedRemaining != maxQuestionRemaining {
		t.Fatalf("pausedRemaining=%v, want clamped %v", r.pausedRemaining, maxQuestionRemaining)
	}
	// Shift pausedAt backwards deterministically (no sleep) to verify QStart shift on resume.
	origStart := r.QStart
	r.pausedAt = r.pausedAt.Add(-5 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("expected Paused=false after resume")
	}
	if !r.QStart.After(origStart.Add(4 * time.Second)) {
		t.Fatalf("expected QStart shifted forward by ~5s on resume: orig=%v now=%v", origStart, r.QStart)
	}

	// Running timer: HOST_EXTEND_TIMER with past QDeadline resets base to now.
	r.QDeadline = time.Now().UTC().Add(-2 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 15}, timer)
	if rem := time.Until(r.QDeadline); rem < 10*time.Second || rem > 16*time.Second {
		t.Fatalf("expected extended deadline ~15s from now, got remaining=%v", rem)
	}

	// Deterministic rejection reasons for PLAYER_ANSWER.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Choice: 1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "wrong_question" {
		t.Fatalf("wrong_question ack = %+v", ack)
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: -1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "invalid_choice" {
		t.Fatalf("negative invalid_choice ack = %+v", ack)
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 2}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "invalid_choice" {
		t.Fatalf("high invalid_choice ack = %+v", ack)
	}

	// Valid answer followed by duplicate answer.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); !ack.Accepted || ack.Choice != 1 {
		t.Fatalf("valid ack = %+v", ack)
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "already_answered" {
		t.Fatalf("duplicate ack = %+v", ack)
	}

	// Expired pause immediately transitions to reveal on resume.
	r.QDeadline = time.Now().UTC().Add(-time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.pausedRemaining != 0 {
		t.Fatalf("expected pausedRemaining=0 when pausing past deadline, got %v", r.pausedRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected reveal when resuming expired pause, got %s", r.Phase)
	}

	// Answer rejected outside active round.
	r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	// p2 already receives reveal frame; ensure round_not_active guard on p1.
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "round_not_active" {
		t.Fatalf("inactive round ack = %+v", ack)
	}

	// Open-ended numeric question: Unicode minus, NaN tolerance clamped to 0, empty rejected, deadline_passed rejected.
	r.WaitForRead = false
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "   "}, timer)
	if ack := r3GameDrainLastAck(t, c1.SendCh); ack.Accepted || ack.Reason != "empty_answer" {
		t.Fatalf("empty_answer ack = %+v", ack)
	}
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "\u22123,5"}, timer)
	if !p1.Answers[1].Correct {
		t.Fatalf("expected Unicode minus with decimal comma to match -3.5, got %+v", p1.Answers[1])
	}
	// Host submission is ignored silently.
	r.handleInbound(InboundMsg{IsHost: true, PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "-3.5"}, timer)
	if _, exists := p2.Answers[1]; exists {
		t.Fatal("host PLAYER_ANSWER must be ignored")
	}
	r.QDeadline = time.Now().UTC().Add(-time.Second)
	c2 := r.Clients[r.clientsByPlayer[p2.ID][firstKey(r.clientsByPlayer[p2.ID])].Conn]
	r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "-3.5"}, timer)
	if ack := r3GameDrainLastAck(t, c2.SendCh); ack.Accepted || ack.Reason != "deadline_passed" {
		t.Fatalf("deadline_passed ack = %+v", ack)
	}
}

func firstKey(m map[*websocket.Conn]*ClientConn) *websocket.Conn {
	for k := range m {
		return k
	}
	return nil
}

func TestR3TieBreakingStatsRedactionAndNavigationHelpers(t *testing.T) {
	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Practice", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10, Practice: true},
		{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
	}
	r := NewRoom("R3TIE1", r3GameNewQuiz("speed", qs))
	pZ := r3GameAddPlayer(r, "sec-z", "pub-2", "Alice", true)
	pB := r3GameAddPlayer(r, "sec-b", "pub-1", "Alice", true)
	pA := r3GameAddPlayer(r, "sec-a", "pub-3", "Aaron", true)
	pC := r3GameAddPlayer(r, "sec-c", "pub-4", "Zara", false)

	// Unrevealed question stats return nil; out-of-bounds returns nil.
	if r.computeQuestionStats(0) != nil || r.computeQuestionStats(-1) != nil || r.computeQuestionStats(99) != nil {
		t.Fatal("expected nil stats for unrevealed or out-of-bounds questions")
	}

	// releaseIdleActiveQuestion reverts 0-answer active question to unplayed, preserves when answered.
	r.Phase = PhaseQuestionActive
	r.QIndex = 0
	r.QuestionStatuses[0] = QuestionActive
	r.releaseIdleActiveQuestion()
	if r.QuestionStatuses[0] != QuestionUnplayed {
		t.Fatalf("expected idle active question reverted to unplayed, got %s", r.QuestionStatuses[0])
	}
	r.QuestionStatuses[0] = QuestionActive
	pZ.Answers[0] = RoundAnswer{Choice: 0, Correct: true, ResponseMs: -250}
	r.releaseIdleActiveQuestion()
	if r.QuestionStatuses[0] != QuestionActive {
		t.Fatalf("expected active question with answer to stay active, got %s", r.QuestionStatuses[0])
	}

	// nextUnrevealedQuestion wraps around and terminates when all revealed.
	r.QuestionStatuses[0] = QuestionRevealed
	r.QuestionStatuses[2] = QuestionRevealed
	if idx, ok := r.nextUnrevealedQuestion(2); !ok || idx != 1 {
		t.Fatalf("nextUnrevealedQuestion(2) = (%d, %v), want (1, true)", idx, ok)
	}
	r.QuestionStatuses[1] = QuestionRevealed
	if _, ok := r.nextUnrevealedQuestion(0); ok {
		t.Fatal("expected nextUnrevealedQuestion to return ok=false when all revealed")
	}

	// Tie-breaking for QuestionStats: negative ResponseMs clamps to 0, tie on ResponseMs breaks by Score desc, Name asc, PublicID asc.
	pB.Answers[0] = RoundAnswer{Choice: 0, Correct: true, ResponseMs: 0}
	pA.Answers[0] = RoundAnswer{Choice: 0, Correct: true, ResponseMs: 0}
	pC.Answers[0] = RoundAnswer{Choice: 1, Correct: false, ResponseMs: 4000}
	// Extra score on Q2 gives pB/pZ same score (1000) while pA has 1000.
	pZ.Answers[2] = RoundAnswer{Choice: 0, Correct: true, ResponseMs: 1000}
	pB.Answers[2] = RoundAnswer{Choice: 0, Correct: true, ResponseMs: 1000}
	pA.Answers[2] = RoundAnswer{Choice: 1, Correct: false, ResponseMs: 1000}
	r.CompletedOrder = []int{0, 0, 1, 2, 99} // intentional duplicate, practice, and out-of-bounds
	r.recomputePlayerCompletedPoints(pZ)
	r.recomputePlayerCompletedPoints(pB)
	r.recomputePlayerCompletedPoints(pA)
	r.recomputePlayerCompletedPoints(pC)
	r.recomputeAllStats()

	qStats := r.computeQuestionStats(0)
	if qStats == nil || qStats.AnsweredCount != 4 || qStats.CorrectCount != 3 || qStats.AccuracyPct != 75 || qStats.AvgResponseMs != 1000 {
		t.Fatalf("qStats = %+v, want answered=4 correct=3 acc=75 avg=1000", qStats)
	}
	// pZ and pB tie on ResponseMs(0), Score, Name("Alice") -> pub-1 beats pub-2; both beat pA on Score!
	if qStats.FastestCorrect == nil || qStats.FastestCorrect.ID != "pub-1" {
		t.Fatalf("FastestCorrect = %+v, want pub-1", qStats.FastestCorrect)
	}

	// PodiumStats deduplicates CompletedOrder, skips practice/out-of-bounds, and applies full tie-breakers.
	pStats := r.computePodiumStats()
	if pStats.TotalQuestionsPlayed != 2 {
		t.Fatalf("TotalQuestionsPlayed=%d, want 2", pStats.TotalQuestionsPlayed)
	}
	if pStats.LongestStreakPlayer == nil || pStats.LongestStreakPlayer.ID != "pub-1" || pStats.LongestStreakPlayer.Streak != 2 {
		t.Fatalf("LongestStreakPlayer = %+v, want pub-1 streak=2", pStats.LongestStreakPlayer)
	}
	// pA avgMs over correct answers only = 0 (Q0 only, 1 correct); pB avgMs = (0+1000)/2 = 500 -> pA wins FastestPlayer.
	if pStats.FastestPlayer == nil || pStats.FastestPlayer.ID != "pub-3" || pStats.FastestPlayer.AvgResponseMs != 0 {
		t.Fatalf("FastestPlayer = %+v, want pub-3 avg=0", pStats.FastestPlayer)
	}

	// sortedLeaderboardRaw + publicLeaderboard redaction during QUESTION_ACTIVE vs QUESTION_REVEAL.
	r.prevRanks = map[string]int{pZ.ID: 3, pB.ID: 1, pA.ID: 2, pC.ID: 4}
	r.Phase = PhaseQuestionActive
	activeRaw := r.sortedLeaderboardRaw()
	if activeRaw[0].PublicID != "pub-1" || activeRaw[1].PublicID != "pub-2" || activeRaw[2].PublicID != "pub-3" || activeRaw[3].PublicID != "pub-4" {
		t.Fatalf("unexpected tie-break order: %v %v %v %v",
			activeRaw[0].PublicID, activeRaw[1].PublicID, activeRaw[2].PublicID, activeRaw[3].PublicID)
	}
	activePub := r.publicLeaderboard(activeRaw)
	for _, entry := range activePub {
		if entry.ID == pZ.ID || entry.ID == pB.ID || entry.ID == pA.ID || entry.ID == pC.ID {
			t.Fatalf("publicLeaderboard leaked secret player ID %q", entry.ID)
		}
		if entry.Answers != nil || entry.LastDelta != 0 || entry.RankDelta != 0 {
			t.Fatalf("QUESTION_ACTIVE publicLeaderboard leaked round info: %+v", entry)
		}
	}

	r.Phase = PhaseQuestionReveal
	revealRaw := r.sortedLeaderboardRaw()
	if revealRaw[1].RankDelta != 1 || revealRaw[2].RankDelta != -1 {
		t.Fatalf("reveal RankDelta got idx1=%d idx2=%d, want 1/-1", revealRaw[1].RankDelta, revealRaw[2].RankDelta)
	}

	// isBetterOfflineReclaim tie-break hierarchy: Score desc, Name asc, PublicID asc.
	if !isBetterOfflineReclaim(&PlayerState{Score: 100}, nil) {
		t.Fatal("any candidate beats nil")
	}
	if !isBetterOfflineReclaim(&PlayerState{Score: 200, Name: "Z", PublicID: "p9"}, &PlayerState{Score: 100, Name: "A", PublicID: "p1"}) {
		t.Fatal("higher Score should win")
	}
	if !isBetterOfflineReclaim(&PlayerState{Score: 100, Name: "Alice", PublicID: "p9"}, &PlayerState{Score: 100, Name: "Bob", PublicID: "p1"}) {
		t.Fatal("lexicographically smaller Name should win tie")
	}
	if !isBetterOfflineReclaim(&PlayerState{Score: 100, Name: "Alice", PublicID: "p1"}, &PlayerState{Score: 100, Name: "Alice", PublicID: "p2"}) {
		t.Fatal("lexicographically smaller PublicID should win tie")
	}

	// buildWebhookPayload omits secret IDs and preserves rank order.
	rawWH, err := buildWebhookPayload("R3TIE1", "R3 Quiz", revealRaw)
	if err != nil {
		t.Fatalf("buildWebhookPayload: %v", err)
	}
	var wh struct {
		RoomCode  string            `json:"room_code"`
		Standings []WebhookStanding `json:"standings"`
	}
	if err := json.Unmarshal(rawWH, &wh); err != nil {
		t.Fatalf("unmarshal webhook: %v", err)
	}
	if len(wh.Standings) != 4 || wh.Standings[0].Rank != 1 || wh.Standings[0].Name != "Alice" {
		t.Fatalf("unexpected webhook standings: %+v", wh.Standings)
	}
}

func TestR3ScoringAndRoomRPCSnapshotIsolationRace(t *testing.T) {
	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "Num", AcceptedAnswers: []string{"42"}, Tolerance: 0.5, TimeSec: 15},
		{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Text", AcceptedAnswers: []string{"résumé"}, TimeSec: 15},
	}
	r := NewRoom("R3RACE", r3GameNewQuiz("speed", qs))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	defer r.Stop()

	p1, err := r.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := r.JoinPlayer(ctx, "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}
	c1 := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	c2 := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	r.Register(c1)
	r.Register(c2)

	// Start round via host message.
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	const workers = 10
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			for j := range 25 {
				_ = CalculateScore("speed", time.Duration(j)*500*time.Millisecond, 15*time.Second, (id+j)%8)
				_ = applyPointsMultiplier(1000, 1.5)
				_ = IsOpenAnswerCorrect(qs[1], "42.2")
				_ = IsOpenAnswerCorrect(qs[2], "resume")
				if stand, err := r.Standings(ctx); err == nil && len(stand) > 0 {
					// Mutating returned slice must not race with actor state.
					stand[0].Score = -99999
				}
				_, _ = r.Info(ctx)
				_, _ = r.QuestionSnapshot(ctx, j%len(qs))
			}
		}(i)
	}
	r.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
	r.SendInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	wg.Wait()

	// Confirm actor state was unaffected by caller mutations of Standings() copies.
	finalStand, err := r.Standings(ctx)
	if err != nil {
		t.Fatalf("final Standings: %v", err)
	}
	for _, s := range finalStand {
		if s.Score < 0 {
			t.Fatalf("room state corrupted by caller mutation of Standings copy: %+v", finalStand)
		}
	}
}
