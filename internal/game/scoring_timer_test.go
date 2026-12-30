package game

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestCalculateScoreSpeedRoundingAndBoundaries(t *testing.T) {
	tests := []struct {
		name     string
		mode     string
		elapsed  time.Duration
		duration time.Duration
		streak   int
		want     int
	}{
		{"speed 1ms into 20s", "speed", time.Millisecond, 20 * time.Second, 1, 1000},
		{"speed 25ms into 1s rounds half", "speed", 25 * time.Millisecond, time.Second, 1, 988},
		{"speed 1ns before deadline", "speed", 20*time.Second - time.Nanosecond, 20 * time.Second, 1, 500},
		{"speed exact double duration", "speed", 40 * time.Second, 20 * time.Second, 1, 500},
		{"speed 10s of 20s streak 1", "speed", 10 * time.Second, 20 * time.Second, 1, 750},
		{"speed 10s of 20s streak 5", "speed", 10 * time.Second, 20 * time.Second, 5, 1150},
		{"speed 10s of 20s streak 6 hits cap", "speed", 10 * time.Second, 20 * time.Second, 6, 1250},
		{"speed 10s of 20s streak 7 stays capped", "speed", 10 * time.Second, 20 * time.Second, 7, 1250},
		{"speed zero elapsed with negative streak", "speed", 0, 15 * time.Second, -1, 1000},
		{"standard ignores elapsed and duration", "standard", 99 * time.Second, 10 * time.Second, 4, 1300},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.streak)
			if got != tc.want {
				t.Errorf("CalculateScore(%q, %v, %v, %d) = %d, want %d", tc.mode, tc.elapsed, tc.duration, tc.streak, got, tc.want)
			}
		})
	}
}

func TestRecomputeCompletedPointsPracticeStreaksAndStats(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Recompute Boundaries",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Practice", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20, Practice: true},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 0, PointsMultiplier: 2},
			{Index: 3, Type: sheets.QuestionTypeMCQ, Prompt: "Q3", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 4, Type: sheets.QuestionTypeMCQ, Prompt: "Q4", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	r := NewRoom("RCMP", quiz)
	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	ps := r.Players[p.ID]
	r.CompletedOrder = []int{0, 1, 2, 3, 4}
	for i := range r.QuestionStatuses {
		r.QuestionStatuses[i] = QuestionRevealed
	}

	// Negative ResponseMs clamps to 0; practice question preserves streak and zeroes points;
	// Q2 uses default 15s duration with 2x multiplier; Q3 missing answer breaks streak;
	// Q4 starts fresh streak of 1.
	ps.Answers = map[int]RoundAnswer{
		0: {Correct: true, ResponseMs: -500},
		1: {Correct: true, ResponseMs: 100, Points: 999},
		2: {Correct: true, ResponseMs: 15000}, // full default 15s => 500 base + 100 streak bonus = 600 * 2x = 1200
		// Q3 intentionally missing -> resets streak to 0
		4: {Correct: true, ResponseMs: 0},
	}

	r.recomputePlayerCompletedPoints(ps)
	if got := ps.Answers[0].Points; got != 1000 {
		t.Errorf("Q0 points (negative ResponseMs clamped) = %d, want 1000", got)
	}
	if got := ps.Answers[1].Points; got != 0 {
		t.Errorf("Q1 practice points = %d, want 0", got)
	}
	if got := ps.Answers[2].Points; got != 1200 {
		t.Errorf("Q2 points (default 15s, streak 2, 2x) = %d, want 1200", got)
	}
	if got := ps.Answers[4].Points; got != 1000 {
		t.Errorf("Q4 points (post-gap streak 1) = %d, want 1000", got)
	}

	// Verify currentStreak ignores trailing practice question.
	r.CompletedOrder = []int{0, 1, 2, 1}
	if got := r.currentStreak(ps); got != 2 {
		t.Errorf("currentStreak with trailing practice = %d, want 2", got)
	}

	// recomputePlayerStats hides LastDelta during PhaseQuestionActive, shows it during PhaseQuestionReveal,
	// and excludes unrevealed questions from Score.
	r.QIndex = 4
	r.QuestionStatuses[4] = QuestionActive
	r.Phase = PhaseQuestionActive
	r.recomputePlayerStats(ps)
	if ps.Score != 2200 {
		t.Errorf("Score excluding active Q4 and practice Q1 = %d, want 2200", ps.Score)
	}
	if ps.LastDelta != 0 {
		t.Errorf("LastDelta during active round = %d, want 0", ps.LastDelta)
	}

	r.QuestionStatuses[4] = QuestionRevealed
	r.Phase = PhaseQuestionReveal
	r.recomputePlayerStats(ps)
	if ps.Score != 3200 || ps.LastDelta != 1000 {
		t.Errorf("reveal stats got Score=%d LastDelta=%d, want 3200/1000", ps.Score, ps.LastDelta)
	}
}

func TestLeaderboardTieBreakingAndRankDeltaRedaction(t *testing.T) {
	r := NewRoom("TIE1", newCovQuizSpec("Tie Break"))
	names := []string{"charlie", "Bob", "alice", "Alice", "Zoe"}
	ids := make(map[string]string, len(names))
	for _, n := range names {
		p, err := r.handleJoin(n)
		if err != nil {
			t.Fatalf("handleJoin(%q): %v", n, err)
		}
		ids[n] = p.ID
	}

	// Force exact case-sensitive name collision after join (handleJoin deduplicates case-insensitively)
	// so we exercise cmp.Compare's byte-order tie-breaking directly.
	r.Players[ids["Alice"]].Name = "Alice"
	r.Players[ids["charlie"]].Score = 1000
	r.Players[ids["Bob"]].Score = 2000
	r.Players[ids["alice"]].Score = 1000
	r.Players[ids["Alice"]].Score = 1000
	r.Players[ids["Zoe"]].Score = 2000
	r.Players[ids["Bob"]].LastDelta = 500
	r.prevRanks = map[string]int{
		ids["Bob"]:     3,
		ids["Zoe"]:     1,
		ids["Alice"]:   2,
		ids["alice"]:   4,
		ids["charlie"]: 5,
	}

	// Outside active phase: Score desc, then cmp.Compare(Name) asc (uppercase before lowercase).
	r.Phase = PhaseLeaderboard
	raw := r.sortedLeaderboardRaw()
	wantOrder := []string{"Bob", "Zoe", "Alice", "alice", "charlie"}
	wantDeltas := []int{2, -1, -1, 0, 0}
	for i, want := range wantOrder {
		if raw[i].Name != want {
			t.Errorf("rank %d name = %q, want %q", i+1, raw[i].Name, want)
		}
		if raw[i].RankDelta != wantDeltas[i] {
			t.Errorf("rank %d (%s) RankDelta = %d, want %d", i+1, raw[i].Name, raw[i].RankDelta, wantDeltas[i])
		}
	}

	// publicLeaderboard swaps ID to PublicID and keeps RankDelta/LastDelta on reveal/leaderboard.
	pubLB := r.publicLeaderboard(raw)
	if pubLB[0].ID != r.Players[ids["Bob"]].PublicID || pubLB[0].ID == ids["Bob"] {
		t.Errorf("publicLeaderboard did not replace internal ID with PublicID: %+v", pubLB[0])
	}
	if pubLB[0].LastDelta != 500 || pubLB[0].RankDelta != 2 {
		t.Errorf("leaderboard phase unexpectedly cleared deltas: %+v", pubLB[0])
	}

	// During QUESTION_ACTIVE, both sortedLeaderboardRaw and publicLeaderboard hide RankDelta and LastDelta.
	r.Phase = PhaseQuestionActive
	activeRaw := r.sortedLeaderboardRaw()
	activePub := r.publicLeaderboard(activeRaw)
	for _, entry := range activePub {
		if entry.RankDelta != 0 || entry.LastDelta != 0 {
			t.Errorf("active phase leaked deltas for %s: RankDelta=%d LastDelta=%d", entry.Name, entry.RankDelta, entry.LastDelta)
		}
	}
}

func TestComputeQuestionStatsTieBreakingAndBounds(t *testing.T) {
	r := NewRoom("QST1", newCovQuizSpec("QStats"))

	// Out-of-bounds and non-revealed return nil.
	for _, idx := range []int{-1, 0, 99} {
		if got := r.computeQuestionStats(idx); got != nil {
			t.Errorf("computeQuestionStats(%d) = %+v, want nil", idx, got)
		}
	}

	r.QuestionStatuses[0] = QuestionRevealed
	// Zero answers returns zeroed stats with nil FastestCorrect.
	empty := r.computeQuestionStats(0)
	if empty == nil || empty.AnsweredCount != 0 || empty.CorrectCount != 0 || empty.AccuracyPct != 0 || empty.AvgResponseMs != 0 || empty.FastestCorrect != nil {
		t.Fatalf("unexpected empty QuestionStats: %+v", empty)
	}

	// Add players to exercise every tie-breaker:
	// - WrongFast is faster (50ms) but wrong -> must NOT win FastestCorrect.
	// - TieLowScore and TieHighA both have 200ms correct -> higher Score wins.
	// - TieHighB and TieHighA have same 200ms and same Score (1500) -> "TieHighA" < "TieHighB" wins.
	// - NegResp has negative ResponseMs clamped to 0 for average and fastest if correct (keep wrong here).
	joinWith := func(name string, score int, ans RoundAnswer) PlayerState {
		p, err := r.handleJoin(name)
		if err != nil {
			t.Fatalf("handleJoin(%s): %v", name, err)
		}
		r.Players[p.ID].Score = score
		r.Players[p.ID].Answers[0] = ans
		return *r.Players[p.ID]
	}

	joinWith("WrongFast", 9000, RoundAnswer{Correct: false, ResponseMs: 50})
	joinWith("TieLowScore", 1000, RoundAnswer{Correct: true, ResponseMs: 200})
	tieHighB := joinWith("TieHighB", 1500, RoundAnswer{Correct: true, ResponseMs: 200})
	tieHighA := joinWith("TieHighA", 1500, RoundAnswer{Correct: true, ResponseMs: 200})
	joinWith("NegResp", 500, RoundAnswer{Correct: false, ResponseMs: -300})

	stats := r.computeQuestionStats(0)
	if stats.AnsweredCount != 5 || stats.CorrectCount != 3 || stats.AccuracyPct != 60 {
		t.Fatalf("unexpected counts/accuracy: %+v", stats)
	}
	// Total clamped ms: 50 + 200 + 200 + 200 + 0 = 650; 650 / 5 = 130.
	if stats.AvgResponseMs != 130 {
		t.Errorf("AvgResponseMs = %d, want 130", stats.AvgResponseMs)
	}
	if stats.FastestCorrect == nil || stats.FastestCorrect.ID != tieHighA.PublicID || stats.FastestCorrect.ID == tieHighB.PublicID {
		t.Fatalf("FastestCorrect = %+v, want %s (%s)", stats.FastestCorrect, tieHighA.Name, tieHighA.PublicID)
	}
}

func TestComputePodiumStatsTieBreakingAndPracticeExclusion(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Podium Tie Break",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "P0", Options: []string{"A", "B"}, CorrectIndex: 0, Practice: true},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0},
		},
	}

	r := NewRoom("POD1", quiz)
	r.CompletedOrder = []int{0}
	if got := r.computePodiumStats(); got.TotalQuestionsPlayed != 0 || got.FastestPlayer != nil || got.LongestStreakPlayer != nil {
		t.Fatalf("practice-only podium stats = %+v, want empty", got)
	}

	r.CompletedOrder = []int{0, 1, 2}
	if got := r.computePodiumStats(); got.TotalQuestionsPlayed != 2 || got.FastestPlayer != nil {
		t.Fatalf("no-player podium stats = %+v, want 2 played and nil awards", got)
	}

	addPlayer := func(name string, score int, answers map[int]RoundAnswer) PlayerState {
		p, err := r.handleJoin(name)
		if err != nil {
			t.Fatalf("handleJoin(%s): %v", name, err)
		}
		r.Players[p.ID].Score = score
		r.Players[p.ID].Answers = answers
		return *r.Players[p.ID]
	}

	// OneCorrect: avg 500ms, pCorrect=1, score=2000.
	// TwoCorrectLow: avg 500ms, pCorrect=2, score=1000 -> beats OneCorrect on pCorrect.
	// TwoCorrectA and TwoCorrectB: avg 500ms, pCorrect=2, score=2000 -> "TwoCorrectA" wins on Name.
	// Practice wrong answer must NOT break streak or pollute avg response time.
	addPlayer("OneCorrect", 2000, map[int]RoundAnswer{
		1: {Correct: true, ResponseMs: 500},
		2: {Correct: false, ResponseMs: 100},
	})
	addPlayer("TwoCorrectLow", 1000, map[int]RoundAnswer{
		1: {Correct: true, ResponseMs: 500},
		2: {Correct: true, ResponseMs: 500},
	})
	addPlayer("TwoCorrectB", 2000, map[int]RoundAnswer{
		0: {Correct: false, ResponseMs: 99999},
		1: {Correct: true, ResponseMs: 500},
		2: {Correct: true, ResponseMs: 500},
	})
	winner := addPlayer("TwoCorrectA", 2000, map[int]RoundAnswer{
		0: {Correct: false, ResponseMs: 99999},
		1: {Correct: true, ResponseMs: 1000},
		2: {Correct: true, ResponseMs: -250}, // negative clamped to 0 -> avg 500ms
	})

	ps := r.computePodiumStats()
	if ps.TotalQuestionsPlayed != 2 {
		t.Errorf("TotalQuestionsPlayed = %d, want 2", ps.TotalQuestionsPlayed)
	}
	// Total answered on scored questions: 8; total correct: 7 -> round(700/8) = 88%.
	if ps.AvgAccuracyPct != 88 {
		t.Errorf("AvgAccuracyPct = %d, want 88", ps.AvgAccuracyPct)
	}
	if ps.FastestPlayer == nil || ps.FastestPlayer.ID != winner.PublicID || ps.FastestPlayer.AvgResponseMs != 500 {
		t.Errorf("FastestPlayer = %+v, want %s with 500ms", ps.FastestPlayer, winner.Name)
	}
	if ps.LongestStreakPlayer == nil || ps.LongestStreakPlayer.ID != winner.PublicID || ps.LongestStreakPlayer.Streak != 2 {
		t.Errorf("LongestStreakPlayer = %+v, want %s with streak 2", ps.LongestStreakPlayer, winner.Name)
	}
}

func TestTimerExpiryAutoRevealsViaRoomLoop(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Timer Expiry",
		DefaultTimeSec: 1,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Fast?", Options: []string{"Yes", "No"}, CorrectIndex: 0, TimeSec: 1},
		},
	}

	room := NewRoom("EXP1", quiz)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	pConn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	room.Register(hostConn)
	room.Register(pConn)

	// Drain until initial LOBBY arrives.
	waitForType := func(ch <-chan []byte, wantType string, wantPhase Phase, timeout time.Duration) StateSyncMsg {
		t.Helper()
		deadline := time.After(timeout)
		for {
			select {
			case raw := <-ch:
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(raw, &probe); err != nil {
					t.Fatalf("unmarshal probe: %v", err)
				}
				if probe.Type == wantType {
					var sync StateSyncMsg
					if wantType == "STATE_SYNC" {
						if err := json.Unmarshal(raw, &sync); err != nil {
							t.Fatalf("unmarshal STATE_SYNC: %v", err)
						}
						if sync.Phase != wantPhase {
							continue
						}
					}
					return sync
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s phase=%s", wantType, wantPhase)
			}
		}
	}

	waitForType(pConn.SendCh, "STATE_SYNC", PhaseLobby, 2*time.Second)

	// Start 1s question; nobody answers, so room timer expiry must auto-reveal.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	active := waitForType(pConn.SendCh, "STATE_SYNC", PhaseQuestionActive, 2*time.Second)
	if active.EndsAtUnixMs <= 0 || active.RemainingMs != 0 {
		t.Errorf("running active sync should expose EndsAtUnixMs only, got ends=%d rem=%d", active.EndsAtUnixMs, active.RemainingMs)
	}

	reveal := waitForType(pConn.SendCh, "STATE_SYNC", PhaseQuestionReveal, 3*time.Second)
	if reveal.QuestionStats == nil || reveal.QuestionStats.AnsweredCount != 0 {
		t.Errorf("unexpected reveal QuestionStats after timeout: %+v", reveal.QuestionStats)
	}
}

func TestPauseResumeShiftsStartAndExpiredPauseReveals(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Pause Edge Cases",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	r := NewRoom("PAU1", quiz)
	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	r.handleRegister(c)

	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// Start Q0, verify WaitForRead pause is ignored, then test normal pause/resume shifts QStart.
	r.WaitForRead = true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("HOST_PAUSE during reading phase must be a no-op")
	}

	// Verify Reading STATE_SYNC reports RemainingMs and zero EndsAtUnixMs.
	snap := r.buildStateSyncSnapshot()
	drainSync := func() StateSyncMsg {
		t.Helper()
		var last StateSyncMsg
		for {
			select {
			case raw := <-c.SendCh:
				var probe struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(raw, &probe) == nil && probe.Type == "STATE_SYNC" {
					var cur StateSyncMsg
					if err := json.Unmarshal(raw, &cur); err != nil {
						t.Fatalf("unmarshal sync: %v", err)
					}
					last = cur
				}
			default:
				return last
			}
		}
	}
	r.sendStateSyncWithSnapshot(c, &snap)
	readSync := drainSync()
	if !readSync.Reading || readSync.RemainingMs != 20000 || readSync.EndsAtUnixMs != 0 {
		t.Errorf("reading sync timer fields mismatch: %+v", readSync)
	}

	// Begin timer, simulate 2s active elapsed, pause for 3s, resume -> QStart shifted forward.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER"}, timer)
	r.QStart = time.Now().UTC().Add(-2 * time.Second)
	r.QDeadline = r.QStart.Add(20 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.Paused {
		t.Fatal("expected Paused=true")
	}
	pausedSnap := r.buildStateSyncSnapshot()
	r.sendStateSyncWithSnapshot(c, &pausedSnap)
	pausedSync := drainSync()
	if !pausedSync.Paused || pausedSync.RemainingMs <= 0 || pausedSync.EndsAtUnixMs != 0 {
		t.Errorf("paused sync timer fields mismatch: %+v", pausedSync)
	}

	r.pausedAt = time.Now().UTC().Add(-3 * time.Second)
	beforeResumeStart := r.QStart
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("expected Paused=false after resume")
	}
	if shift := r.QStart.Sub(beforeResumeStart); shift < 2500*time.Millisecond || shift > 4*time.Second {
		t.Errorf("QStart shift on resume = %v, want ~3s", shift)
	}

	// Extend boundary: 300s accepted, 301s and -5s ignored.
	deadlineBefore := r.QDeadline
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: -5}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
	if !r.QDeadline.Equal(deadlineBefore) {
		t.Fatal("out-of-bounds HOST_EXTEND_TIMER mutated QDeadline")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	if got := r.QDeadline.Sub(deadlineBefore); got != 300*time.Second {
		t.Errorf("HOST_EXTEND_TIMER(300) delta = %v, want 300s", got)
	}

	// Pausing after deadline clamps pausedRemaining to 0; resuming immediately reveals.
	r.QDeadline = time.Now().UTC().Add(-2 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.pausedRemaining != 0 {
		t.Errorf("pausedRemaining past deadline = %v, want 0", r.pausedRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Errorf("resuming expired pause Phase = %s, want QUESTION_REVEAL", r.Phase)
	}

	// Extending after deadline on an active question resets deadline into the future.
	r.WaitForRead = false
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	r.QDeadline = time.Now().UTC().Add(-5 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10}, timer)
	if time.Until(r.QDeadline) <= 0 {
		t.Errorf("expected future QDeadline after extend, got %v", r.QDeadline)
	}

	// Practice reveal clears prevRanks so the following scored question has no stale RankDelta.
	r.Quiz.Questions[0].Practice = true
	r.QIndex = 0
	r.prevRanks = map[string]int{p.ID: 2}
	r.transitionToReveal()
	if len(r.prevRanks) != 0 {
		t.Errorf("practice reveal should clear prevRanks, got %+v", r.prevRanks)
	}

	// releaseIdleActiveQuestion resets unanswered active question back to unplayed.
	r.QIndex = 1
	r.Phase = PhaseQuestionActive
	r.QuestionStatuses[1] = QuestionActive
	r.releaseIdleActiveQuestion()
	if r.QuestionStatuses[1] != QuestionUnplayed {
		t.Errorf("releaseIdleActiveQuestion status = %s, want unplayed", r.QuestionStatuses[1])
	}
}

func TestDeterministicTieBreakingPublicIDAndRaceStandings(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "PublicID Tie Break",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0},
		},
	}

	// Verify PublicID breaks exact Score + Name ties identically across repeated runs.
	r := NewRoom("DET1", quiz)
	p1, err := r.handleJoin("SameName")
	if err != nil {
		t.Fatalf("handleJoin p1: %v", err)
	}
	p2, err := r.handleJoin("OtherA")
	if err != nil {
		t.Fatalf("handleJoin p2: %v", err)
	}
	p3, err := r.handleJoin("OtherB")
	if err != nil {
		t.Fatalf("handleJoin p3: %v", err)
	}

	// Force identical Score and identical Name across all three players with explicit PublicIDs.
	r.Players[p1.ID].PublicID = "p30"
	r.Players[p2.ID].PublicID = "p10"
	r.Players[p3.ID].PublicID = "p20"
	for _, id := range []string{p1.ID, p2.ID, p3.ID} {
		ps := r.Players[id]
		ps.Name = "Same"
		ps.Score = 1500
		ps.HasEverConnected = true
		ps.Connected = false
		ps.Answers = map[int]RoundAnswer{
			0: {Correct: true, ResponseMs: 400},
			1: {Correct: true, ResponseMs: 400},
		}
	}
	r.QuestionStatuses[0] = QuestionRevealed
	r.QuestionStatuses[1] = QuestionRevealed
	r.CompletedOrder = []int{0, 1}

	for iter := 0; iter < 50; iter++ {
		r.Phase = PhaseLeaderboard
		reclaimed, ok, err := r.handleJoinWithCookie("Same", "")
		if err != nil || !ok || reclaimed.PublicID != "p10" {
			t.Fatalf("iter %d: non-deterministic offline reclaim: reclaimed=%+v ok=%v err=%v", iter, reclaimed.PublicID, ok, err)
		}
		r.Phase = PhasePodium
		lb := r.publicLeaderboard(r.sortedLeaderboardRaw())
		if len(lb) != 3 || lb[0].ID != "p10" || lb[1].ID != "p20" || lb[2].ID != "p30" {
			t.Fatalf("iter %d: non-deterministic leaderboard order: %+v", iter, []string{lb[0].ID, lb[1].ID, lb[2].ID})
		}
		qs := r.computeQuestionStats(0)
		if qs == nil || qs.FastestCorrect == nil || qs.FastestCorrect.ID != "p10" {
			t.Fatalf("iter %d: non-deterministic FastestCorrect: %+v", iter, qs)
		}
		ps := r.computePodiumStats()
		if ps == nil || ps.FastestPlayer == nil || ps.FastestPlayer.ID != "p10" {
			t.Fatalf("iter %d: non-deterministic FastestPlayer: %+v", iter, ps)
		}
		if ps.LongestStreakPlayer == nil || ps.LongestStreakPlayer.ID != "p10" {
			t.Fatalf("iter %d: non-deterministic LongestStreakPlayer: %+v", iter, ps)
		}
	}

	// Concurrent -race check on Standings() snapshot determinism.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	defer r.Stop()

	done := make(chan error, 8)
	for g := 0; g < 8; g++ {
		go func() {
			for i := 0; i < 20; i++ {
				lb, err := r.Standings(ctx)
				if err != nil {
					done <- err
					return
				}
				if len(lb) != 3 || lb[0].ID != "p10" || lb[1].ID != "p20" || lb[2].ID != "p30" {
					done <- context.DeadlineExceeded
					return
				}
			}
			done <- nil
		}()
	}
	for g := 0; g < 8; g++ {
		if err := <-done; err != nil {
			t.Fatalf("concurrent Standings determinism check failed: %v", err)
		}
	}
}
