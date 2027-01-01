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

func r171TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r171",
		Title:          "Room Harden R171 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R171 Q1", Options: []string{"Option1", "Option2"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR171ConcurrentRaceAndConfig(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"result":"success"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R171RM", r171TestQuiz())
	room.SetMaxPlayers(10)
	if room.maxPlayersLimit() != 10 {
		t.Errorf("expected max players limit 10, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	workers := 10

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "PlayerR171")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Info(pCtx)
				_, _ = room.Standings(pCtx)
			}
		}(i)
	}

	wg.Wait()

	_ = room.ConfigureRoom(ctx, boolPtr(false), intPtr(2), "en")
	standings, err := room.Standings(ctx)
	if err == nil && len(standings) > 0 {
		room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "R171RM", "R171 Summary", standings)
	}

	// Test nickname sanitization and deduplication edges
	san := sanitizeNickname("   <b>Bad</b> Nickname!   ")
	if san == "" {
		t.Error("sanitized nickname should not be empty")
	}

	d1 := room.deduplicateName("User")
	d2 := room.deduplicateName("User")
	if d1 == d2 && d1 != "" {
		t.Logf("dedup names: %q, %q", d1, d2)
	}
}
