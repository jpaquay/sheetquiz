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

func r207TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r207",
		Title:          "Room Harden R207 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R207 Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR207Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM207", r207TestQuizSpec())
	room.SetMaxPlayers(100)
	if room.maxPlayersLimit() != 100 {
		t.Errorf("expected max players limit 100, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 3
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
		}(i)
	}
	wg.Wait()

	clean := sanitizeNickname("   <b>Player R207</b>   ")
	if clean == "" {
		t.Error("expected non-empty sanitized nickname")
	}

	dedup := room.deduplicateName("TestUser")
	if dedup == "" {
		t.Error("expected deduplicated name")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	standings, _ := room.Standings(ctx)
	room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "RM207", "Summary R207", standings)

	if clampAnswerText("   r207 answer test   ") != "r207 answer test" {
		t.Error("expected clamped answer text")
	}
}
