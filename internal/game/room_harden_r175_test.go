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

func r175TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r175",
		Title:          "Room Harden R175 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R175 Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR175ReclaimAndHelpers(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R175RM", r175TestQuiz())
	room.SetMaxPlayers(15)
	if room.maxPlayersLimit() != 15 {
		t.Errorf("expected max players limit 15, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Test nickname normalization and clamping
	norm := normalizeNicknameKey("  Test User #1!  ")
	if norm == "" {
		t.Error("normalized key should not be empty")
	}

	clamped := clampAnswerText("   A very long answer text that exceeds normal limits and should be handled gracefully without issues or panics in the room state machine engine.   ")
	if clamped == "" {
		t.Error("clamped answer text should not be empty")
	}

	// Test isBetterOfflineReclaim logic
	p1 := PlayerState{ID: "p1", Connected: false, Score: 100}
	p2 := PlayerState{ID: "p2", Connected: false, Score: 200}
	if !isBetterOfflineReclaim(&p2, &p1) {
		t.Error("expected p2 to be better offline reclaim than p1")
	}

	// Concurrent room queries under race detector
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "R175Player")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _ = room.Standings(pCtx)
				_, _ = room.Info(pCtx)
				room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "R175RM", "Summary", []PlayerState{pState})
			}
		}(i)
	}
	wg.Wait()
}
