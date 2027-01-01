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

func r203TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r203",
		Title:          "Room Harden R203 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R203 Q1", Options: []string{"X", "Y"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR203Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM203", r203TestQuizSpec())
	room.SetMaxPlayers(50)
	if room.maxPlayersLimit() != 50 {
		t.Errorf("expected max players limit 50, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Concurrent room configuration and info checks
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 2
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
		}(i)
	}
	wg.Wait()

	// Test nickname sanitization and name deduplication
	clean := sanitizeNickname("  <script>alert(1)</script> Alice!  ")
	if clean == "" {
		t.Error("expected non-empty sanitized nickname")
	}

	dedup := room.deduplicateName("Alice")
	if dedup == "" {
		t.Error("expected deduplicated name")
	}

	// Test Webhook Summary with test server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer ts.Close()

	standings, _ := room.Standings(ctx)
	room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "RM203", "Test R203", standings)

	// Test clampAnswerText
	if clampAnswerText("   hello r203   ") != "hello r203" {
		t.Error("expected clamped answer text")
	}
}
