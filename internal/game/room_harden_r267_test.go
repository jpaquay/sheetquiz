package game

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func makeR267Quiz(scoringMode string) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r267-fixture",
		Title:          "R267 Hardening Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    scoringMode,
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 0",
				Options:      []string{"A0", "B0"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1",
				Options:      []string{"A1", "B1"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
			{
				Index:        2,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     true,
				Prompt:       "Practice Question 2",
				Options:      []string{"P0", "P1"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
		},
	}
}

func TestGameHardenR267ReopenEarlierQuestionRecomputesDownstreamStreaks(t *testing.T) {
	r := NewRoom("R267AA", makeR267Quiz("standard"))
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	p, err := r.handleJoin("PlayerAlpha")
	if err != nil {
		t.Fatalf("handleJoin failed: %v", err)
	}

	// Reveal Q0 with a correct answer: streak 1 -> 1000 pts.
	r.QIndex = 0
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.transitionToReveal()

	// Reveal Q1 with a correct answer: streak 2 -> 1100 pts (total 2100).
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	r.transitionToReveal()

	got := r.Players[p.ID]
	if got.Score != 2100 || got.Streak != 2 {
		t.Fatalf("before reopen: score=%d streak=%d, want 2100/2", got.Score, got.Streak)
	}
	if got.Answers[1].Points != 1100 {
		t.Fatalf("before reopen: Q1 points=%d, want 1100", got.Answers[1].Points)
	}

	// Reopening Q0 clears only Q0 points and removes Q0 from CompletedOrder,
	// preserving Q1's previously awarded points per the room reopen contract.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)

	if r.Phase != PhaseQuestionActive || r.QIndex != 0 {
		t.Fatalf("after reopen: phase=%s qIndex=%d, want QUESTION_ACTIVE/0", r.Phase, r.QIndex)
	}
	if len(r.CompletedOrder) != 1 || r.CompletedOrder[0] != 1 {
		t.Fatalf("after reopen: CompletedOrder=%v, want [1]", r.CompletedOrder)
	}
	if got.Streak != 1 {
		t.Fatalf("after reopen: streak=%d, want 1", got.Streak)
	}
	if got.Answers[1].Points != 1100 || got.Score != 1100 {
		t.Fatalf("after reopen: Q1=%d score=%d, want preserved 1100/1100", got.Answers[1].Points, got.Score)
	}
	if _, exists := got.Answers[0]; exists {
		t.Fatalf("after reopen: expected Q0 answer to be cleared")
	}

	// Re-answering Q0 and revealing puts CompletedOrder=[1,0], and HOST_OVERRIDE_ANSWER
	// recomputes CompletedOrder chronologically (Q1=1000, Q0=1100 -> 2100).
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.transitionToReveal()

	if len(r.CompletedOrder) != 2 || r.CompletedOrder[0] != 1 || r.CompletedOrder[1] != 0 {
		t.Fatalf("after re-reveal: CompletedOrder=%v, want [1 0]", r.CompletedOrder)
	}
	okTrue := true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: p.ID, Correct: &okTrue}, timer)
	if got.Answers[1].Points != 1000 || got.Answers[0].Points != 1100 {
		t.Fatalf("after override recompute: Q1=%d Q0=%d, want 1000/1100", got.Answers[1].Points, got.Answers[0].Points)
	}
	if got.Score != 2100 || got.Streak != 2 {
		t.Fatalf("after override recompute: score=%d streak=%d, want 2100/2", got.Score, got.Streak)
	}

	// Reopening a practice question must not disturb scored totals or streaks.
	r.QIndex = 2
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Choice: 0}, timer)
	r.transitionToReveal()
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 2}, timer)
	if got.Score != 2100 || got.Streak != 2 {
		t.Fatalf("after practice reopen: score=%d streak=%d, want 2100/2", got.Score, got.Streak)
	}
}

func TestGameHardenR267HostGotoPauseExtendAndSnapshotEdges(t *testing.T) {
	quiz := makeR267Quiz("standard")
	quiz.Questions = append(quiz.Questions, sheets.QuestionSpec{
		Index:        3,
		Type:         sheets.QuestionTypeMCQ,
		Prompt:       "Out-of-bounds answer key MCQ",
		Options:      []string{"Opt0", "Opt1"},
		CorrectIndex: 9,
		TimeSec:      15,
	})
	r := NewRoom("R267BB", quiz)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	p, err := r.handleJoin("PlayerBeta")
	if err != nil {
		t.Fatalf("handleJoin failed: %v", err)
	}

	// Reveal Q1 first so we have a revealed destination for HOST_GOTO.
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.transitionToReveal()

	// Jump to Q0 (0 answers), then jump back to Q1: Q0 releases to unplayed.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	if r.QuestionStatuses[0] != QuestionActive {
		t.Fatalf("expected Q0 active, got %s", r.QuestionStatuses[0])
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	if r.QuestionStatuses[0] != QuestionUnplayed {
		t.Fatalf("expected idle Q0 released to unplayed, got %s", r.QuestionStatuses[0])
	}
	if r.Phase != PhaseQuestionReveal || r.QIndex != 1 {
		t.Fatalf("expected reveal on Q1, got phase=%s idx=%d", r.Phase, r.QIndex)
	}

	// Jump to Q0, record an answer, jump to Q1, then return to Q0: answer and active status remain.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	if r.QuestionStatuses[0] != QuestionActive {
		t.Fatalf("expected answered Q0 to stay active, got %s", r.QuestionStatuses[0])
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	if _, ok := r.Players[p.ID].Answers[0]; !ok {
		t.Fatalf("expected Q0 answer preserved across HOST_GOTO round-trip")
	}

	// Pause when deadline is already in the past clamps pausedRemaining to 0;
	// extending while paused prevents immediate reveal on resume.
	r.QDeadline = time.Now().UTC().Add(-2 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.Paused || r.pausedRemaining != 0 {
		t.Fatalf("expected paused with 0 remaining, got paused=%v rem=%v", r.Paused, r.pausedRemaining)
	}
	// Invalid extension values are ignored.
	for _, badSec := range []int{0, -5, 301} {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: badSec}, timer)
	}
	if r.pausedRemaining != 0 {
		t.Fatalf("expected invalid extensions ignored, got rem=%v", r.pausedRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10}, timer)
	if r.pausedRemaining != 10*time.Second {
		t.Fatalf("expected pausedRemaining=10s, got %v", r.pausedRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused || r.Phase != PhaseQuestionActive {
		t.Fatalf("expected resumed active phase, got paused=%v phase=%s", r.Paused, r.Phase)
	}

	// Reading-mode timer extension clamps to maxQuestionRemaining (15m).
	wait := true
	if err := r.applyRoomConfig(&wait, nil, ""); err != nil {
		t.Fatalf("applyRoomConfig failed: %v", err)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)
	if !r.Reading {
		t.Fatalf("expected Reading=true when WaitForRead=true")
	}
	r.readingDuration = maxQuestionRemaining - 5*time.Second
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("expected readingDuration clamped to %v, got %v", maxQuestionRemaining, r.readingDuration)
	}

	// QuestionSnapshot bounds and answer redaction checks.
	if _, err := r.buildQuestionSnapshot(-1); !errors.Is(err, ErrInvalidQuestion) {
		t.Fatalf("expected ErrInvalidQuestion for -1, got %v", err)
	}
	if _, err := r.buildQuestionSnapshot(len(quiz.Questions)); !errors.Is(err, ErrInvalidQuestion) {
		t.Fatalf("expected ErrInvalidQuestion for len, got %v", err)
	}
	activeSnap, err := r.buildQuestionSnapshot(0)
	if err != nil {
		t.Fatalf("buildQuestionSnapshot(0) failed: %v", err)
	}
	if activeSnap.Revealed || activeSnap.CorrectIndex != -1 || activeSnap.CorrectAnswer != "" {
		t.Fatalf("active snapshot leaked answer key: %+v", activeSnap)
	}
	r.QuestionStatuses[3] = QuestionRevealed
	oobSnap, err := r.buildQuestionSnapshot(3)
	if err != nil {
		t.Fatalf("buildQuestionSnapshot(3) failed: %v", err)
	}
	if !oobSnap.Revealed || oobSnap.CorrectIndex != -1 || oobSnap.CorrectAnswer != "" {
		t.Fatalf("expected -1/empty for out-of-bounds CorrectIndex, got %+v", oobSnap)
	}
}

func TestGameHardenR267ConcurrentReopenGotoPauseAndSnapshotRace(t *testing.T) {
	hub := NewHub(5*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(makeR267Quiz("speed"))
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var playerIDs [4]string
	for i := range playerIDs {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Runner%d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d failed: %v", i, err)
		}
		playerIDs[i] = p.ID
	}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 40 {
				if _, ok := hub.GetRoom(room.Code); !ok {
					t.Errorf("GetRoom unexpectedly missed %s", room.Code)
					return
				}
				switch (id + i) % 5 {
				case 0:
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: i % 3})
				case 1:
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: i % 2})
				case 2:
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
				case 3:
					pid := playerIDs[(id+i)%len(playerIDs)]
					room.SendInbound(InboundMsg{PlayerID: pid, Type: "PLAYER_ANSWER", QuestionIndex: i % 3, Choice: i % 2})
				case 4:
					_, _ = room.Info(ctx)
					_, _ = room.Standings(ctx)
					_, _ = room.QuestionSnapshot(ctx, i%3)
				}
			}
		}(g)
	}
	wg.Wait()

	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("final Info failed: %v", err)
	}
	if info.PlayerCount != len(playerIDs) {
		t.Fatalf("final PlayerCount=%d, want %d", info.PlayerCount, len(playerIDs))
	}
}
