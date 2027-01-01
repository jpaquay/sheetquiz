package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r211TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r211",
		Title:          "Room Harden R211 Quiz",
		Lang:           "en",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R211 Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR211ConcurrentAndSanitization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM211", r211TestQuizSpec())
	room.SetMaxPlayers(50)
	if room.maxPlayersLimit() != 50 {
		t.Errorf("expected max players limit 50, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 5
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			clean := sanitizeNickname("   <b>Player R211</b>   ")
			if clean == "" {
				t.Error("expected non-empty sanitized nickname")
			}
			dedup := room.deduplicateName("User211")
			if dedup == "" {
				t.Error("expected deduplicated name")
			}
			_ = clampAnswerText("   r211 answer test   ")
		}(i)
	}
	wg.Wait()

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Errorf("unexpected error getting standings: %v", err)
	}
	if standings == nil {
		t.Error("expected non-nil standings")
	}
}
