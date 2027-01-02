package game

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r287MixedQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R287 Hardening Quiz",
		ScoringMode: "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     true,
				Prompt:       "Practice Q0?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Scored Q1?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:            2,
				Type:             sheets.QuestionTypeMCQ,
				Prompt:           "Scored Q2?",
				Options:          []string{"A", "B"},
				CorrectIndex:     1,
				PointsMultiplier: 1.5,
				TimeSec:          20,
			},
		},
	}
}

func TestGameHardenR287RankDeltaAcrossPracticeAndScoredReveals(t *testing.T) {
	r := NewRoom("R287RD", r287MixedQuiz())
	p1, _, err := r.handleJoinWithCookie("Unit Alpha", "")
	if err != nil {
		t.Fatalf("join p1: %v", err)
	}
	p2, _, err := r.handleJoinWithCookie("Unit Beta", "")
	if err != nil {
		t.Fatalf("join p2: %v", err)
	}
	r.Players[p1.ID].Connected = true
	r.Players[p1.ID].HasEverConnected = true
	r.Players[p2.ID].Connected = true
	r.Players[p2.ID].HasEverConnected = true

	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// Q0 is practice: override must keep Points=0 and streak unaffected.
	r.QIndex = 0
	r.startQuestion(timer, false)
	r.Players[p1.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, ResponseMs: 500}
	r.transitionToReveal()
	if len(r.prevRanks) != 0 {
		t.Fatalf("practice reveal must leave prevRanks empty, got %v", r.prevRanks)
	}
	overrideTrue := true
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: p1.ID,
		Correct:        &overrideTrue,
	}, timer)
	if ans := r.Players[p1.ID].Answers[0]; ans.Points != 0 || !ans.Correct {
		t.Fatalf("practice override = %+v, want Correct=true Points=0", ans)
	}
	if r.Players[p1.ID].Score != 0 || r.Players[p1.ID].Streak != 0 {
		t.Fatalf("practice override mutated score/streak: score=%d streak=%d", r.Players[p1.ID].Score, r.Players[p1.ID].Streak)
	}

	// Q1 (first scored): p1 right (fast), p2 wrong. prevRanks must be empty so RankDelta is 0.
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.Players[p1.ID].Answers[1] = RoundAnswer{Choice: 0, Correct: true, Points: 975, ResponseMs: 1000}
	r.Players[p2.ID].Answers[1] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 1000}
	r.transitionToReveal()
	if len(r.prevRanks) != 0 {
		t.Fatalf("first scored reveal must have empty prevRanks, got %v", r.prevRanks)
	}
	lb1 := r.sortedLeaderboardRaw()
	if lb1[0].ID != p1.ID || lb1[0].RankDelta != 0 || lb1[1].RankDelta != 0 {
		t.Fatalf("unexpected first scored lb: %+v", lb1)
	}

	// Q2 (second scored): p1 wrong, p2 right. p2 moves from rank 2 -> 1 (+1), p1 moves 1 -> 2 (-1).
	r.QIndex = 2
	r.startQuestion(timer, false)
	r.Players[p1.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: false, Points: 0, ResponseMs: 1000}
	r.Players[p2.ID].Answers[2] = RoundAnswer{Choice: 1, Correct: true, Points: 1425, ResponseMs: 2000}
	// While active, public leaderboard and STATE_SYNC hide RankDelta/LastDelta.
	pubActive := r.publicLeaderboard(r.sortedLeaderboardRaw())
	for _, entry := range pubActive {
		if entry.RankDelta != 0 || entry.LastDelta != 0 {
			t.Fatalf("active round leaked deltas in publicLeaderboard: %+v", entry)
		}
	}
	r.transitionToReveal()
	lb2 := r.sortedLeaderboardRaw()
	if lb2[0].ID != p2.ID || lb2[0].RankDelta != 1 {
		t.Fatalf("expected p2 at rank 1 with RankDelta=+1, got id=%q delta=%d", lb2[0].ID, lb2[0].RankDelta)
	}
	if lb2[1].ID != p1.ID || lb2[1].RankDelta != -1 {
		t.Fatalf("expected p1 at rank 2 with RankDelta=-1, got id=%q delta=%d", lb2[1].ID, lb2[1].RankDelta)
	}

	// Override p1 on Q1 to wrong and ensure recomputation preserves valid state.
	overrideFalse := false
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  1,
		TargetPlayerID: p1.ID,
		Correct:        &overrideFalse,
	}, timer)
	if r.Players[p1.ID].Score != 0 || r.Players[p1.ID].Streak != 0 {
		t.Fatalf("expected p1 score=0 streak=0 after Q1 override false, got score=%d streak=%d", r.Players[p1.ID].Score, r.Players[p1.ID].Streak)
	}
}

func TestGameHardenR287ReopenResetAndIdleReleaseOrder(t *testing.T) {
	r := NewRoom("R287RO", r287MixedQuiz())
	p1, _, err := r.handleJoinWithCookie("Unit Gamma", "")
	if err != nil {
		t.Fatalf("join p1: %v", err)
	}
	r.Players[p1.ID].Connected = true
	r.Players[p1.ID].HasEverConnected = true

	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// Start Q1 (no answers yet), jump to Q2 -> Q1 released back to unplayed.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	if r.QuestionStatuses[1] != QuestionActive {
		t.Fatalf("Q1 status = %q, want active", r.QuestionStatuses[1])
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2}, timer)
	if r.QuestionStatuses[1] != QuestionUnplayed {
		t.Fatalf("idle Q1 status after goto Q2 = %q, want unplayed", r.QuestionStatuses[1])
	}

	// Record an answer on Q2 and reveal it.
	r.Players[p1.ID].Answers[2] = RoundAnswer{Choice: 1, Correct: true, Points: 1000, ResponseMs: 800}
	r.transitionToReveal()
	if r.QuestionStatuses[2] != QuestionRevealed || len(r.CompletedOrder) != 1 {
		t.Fatalf("expected Q2 revealed in CompletedOrder, status=%q order=%v", r.QuestionStatuses[2], r.CompletedOrder)
	}

	// Reopening Q2 clears its answer and removes it from CompletedOrder.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 2}, timer)
	if r.Phase != PhaseQuestionActive || r.QuestionStatuses[2] != QuestionActive {
		t.Fatalf("after reopen Q2: phase=%q status=%q", r.Phase, r.QuestionStatuses[2])
	}
	if _, exists := r.Players[p1.ID].Answers[2]; exists {
		t.Fatal("expected p1 answer on Q2 to be cleared on reopen")
	}
	if len(r.CompletedOrder) != 0 {
		t.Fatalf("expected empty CompletedOrder after reopening sole completed Q2, got %v", r.CompletedOrder)
	}

	// Mark all questions revealed, move to lobby, and verify HOST_NEXT reveals Q0 safely.
	for i := range r.QuestionStatuses {
		r.QuestionStatuses[i] = QuestionRevealed
	}
	r.Phase = PhaseLobby
	r.QIndex = 2
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionReveal || r.QIndex != 0 {
		t.Fatalf("HOST_NEXT from lobby with all revealed = (phase=%q qIdx=%d), want (QUESTION_REVEAL, 0)", r.Phase, r.QIndex)
	}
}

func TestGameHardenR287NormalizeAnswerTextAndPodiumTieBreaks(t *testing.T) {
	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"œuf", "æther", "straße", "naïve"},
	}
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"ŒUF", true},
		{"ÆTHER", true},
		{"STRAẞE", true},
		{"nai\u0308ve\u200b", true},
		{"!!!", false},
	} {
		if got := IsOpenAnswerCorrect(textQ, tc.in); got != tc.want {
			t.Errorf("IsOpenAnswerCorrect(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	wildQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{" * "},
	}
	if IsOpenAnswerCorrect(wildQ, "!!!") {
		t.Error("wildcard answer must reject punctuation-only guess")
	}
	if !IsOpenAnswerCorrect(wildQ, "ok") {
		t.Error("wildcard answer must accept alphanumeric guess")
	}

	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"−42,5"},
		Tolerance:       math.NaN(),
	}
	if !IsOpenAnswerCorrect(numQ, "-42.5") {
		t.Error("expected Unicode minus EU decimal match with NaN tolerance clamped to 0")
	}
	if IsOpenAnswerCorrect(numQ, "-42.4") {
		t.Error("expected mismatch outside clamped 0 tolerance")
	}

	if got := applyPointsMultiplier(1000, math.NaN()); got != 1000 {
		t.Fatalf("applyPointsMultiplier NaN = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, math.Inf(1)); got != 1000 {
		t.Fatalf("applyPointsMultiplier +Inf = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, 1e308); got != 1000 {
		t.Fatalf("applyPointsMultiplier overflow = %d, want 1000", got)
	}
	if got := questionDuration(math.MaxInt); got <= 0 {
		t.Fatalf("questionDuration overflow = %v, want positive clamped duration", got)
	}

	// Deterministic tie-breaking on PublicID when ResponseMs, Score, and Name match.
	r := NewRoom("R287TB", r287MixedQuiz())
	pA := &PlayerState{
		ID:       "id-a",
		PublicID: "p2",
		Name:     "Same Name",
		Score:    1000,
		Answers:  map[int]RoundAnswer{1: {Correct: true, Points: 1000, ResponseMs: 1200}},
	}
	pB := &PlayerState{
		ID:       "id-b",
		PublicID: "p1",
		Name:     "Same Name",
		Score:    1000,
		Answers:  map[int]RoundAnswer{1: {Correct: true, Points: 1000, ResponseMs: 1200}},
	}
	r.Players[pA.ID] = pA
	r.Players[pB.ID] = pB
	r.QuestionStatuses[1] = QuestionRevealed
	r.CompletedOrder = []int{1}

	qs := r.computeQuestionStats(1)
	if qs == nil || qs.FastestCorrect == nil || qs.FastestCorrect.ID != "p1" {
		t.Fatalf("computeQuestionStats tie-break = %+v, want PublicID p1", qs)
	}
	ps := r.computePodiumStats()
	if ps == nil || ps.FastestPlayer == nil || ps.FastestPlayer.ID != "p1" {
		t.Fatalf("computePodiumStats fastest tie-break = %+v, want PublicID p1", ps)
	}
	if ps.LongestStreakPlayer == nil || ps.LongestStreakPlayer.ID != "p1" {
		t.Fatalf("computePodiumStats streak tie-break = %+v, want PublicID p1", ps)
	}
}

func TestGameHardenR287ConcurrentJoinReopenOverrideAndHubRace(t *testing.T) {
	hub := NewHubWithMaxRooms(5*time.Minute, time.Hour, 4)
	defer hub.Close()

	r, err := hub.CreateRoom(r287MixedQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := fmt.Sprintf("Unit %d", i)
			p, _, err := r.JoinOrReclaimPlayer(ctx, name, "")
			if err != nil {
				return
			}
			_, _, _ = r.PlayerSession(ctx, p.ID)
			_, _ = r.Standings(ctx)
			_, _ = r.Info(ctx)
			_, _ = hub.GetRoom(r.Code)
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		waitFalse := false
		practice := 1
		_ = r.ConfigureRoom(ctx, &waitFalse, &practice, "fr")
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 1})
		overrideTrue := true
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: "missing", Correct: &overrideTrue})
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard})
		_ = hub.SweepExpired()
	}()

	wg.Wait()

	info, err := r.Info(ctx)
	if err != nil {
		t.Fatalf("Info after race: %v", err)
	}
	raw, err := json.Marshal(info)
	if err != nil || len(raw) == 0 {
		t.Fatalf("marshal RoomInfo: err=%v raw=%q", err, raw)
	}
}
