package game

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r179TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r179",
		Title:          "Room Harden R179 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R179 Q1", Options: []string{"OptA", "OptB"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R179 Q2", AcceptedAnswers: []string{"Answer2"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR179ComprehensiveEdges(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	room := NewRoom("R179RM", r179TestQuiz())
	room.SetMaxPlayers(20)
	if room.maxPlayersLimit() != 20 {
		t.Errorf("expected max players limit 20, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Check initial practice status before configuring room
	if room.isQuestionPractice(0) {
		t.Error("expected question 0 not to be practice initially")
	}

	// Test configuration and helpers
	if err := room.SetWaitForRead(true); err != nil {
		t.Errorf("unexpected error setting wait for read: %v", err)
	}

	if err := room.ConfigureRoom(ctx, boolPtr(false), intPtr(0), "fr"); err != nil {
		t.Errorf("unexpected error configuring room: %v", err)
	}

	if room.hasAnyAnswers() {
		t.Error("expected no answers initially")
	}

	// Test question duration and points multiplier helpers
	if qd := questionDuration(15); qd != 15*time.Second {
		t.Errorf("expected 15s duration, got %v", qd)
	}
	if qdZero := questionDuration(0); qdZero <= 0 {
		t.Errorf("expected fallback duration for zero, got %v", qdZero)
	}

	if pts := applyPointsMultiplier(100, 1.5); pts != 150 {
		t.Errorf("expected 150 points, got %d", pts)
	}

	// Concurrent joins, cookie reclaims, and session checks
	var wg sync.WaitGroup
	workers := 12

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 5*time.Second)
			defer pCancel()

			nickname := "PlayerR179"
			pState, err := room.JoinPlayer(pCtx, nickname)
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _, _ = room.JoinOrReclaimPlayer(pCtx, nickname, pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Info(pCtx)
				_, _ = room.Standings(pCtx)
			}
		}(i)
	}
	wg.Wait()

	standings, err := room.Standings(ctx)
	if err == nil && len(standings) > 0 {
		room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "R179RM", "R179 Summary", standings)
	}
}
