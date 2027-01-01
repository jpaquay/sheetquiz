package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r223TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r223",
		Title:          "Room Harden R223 Quiz",
		Lang:           "en",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R223 Q1", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R223 Q2", AcceptedAnswers: []string{"223"}, Tolerance: 0.1, TimeSec: 15},
		},
	}
}

func TestRoomHardenR223Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM223", r223TestQuizSpec())
	room.SetMaxPlayers(100)
	if room.maxPlayersLimit() != 100 {
		t.Errorf("expected max players limit 100, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 5
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			clean := sanitizeNickname("   <b>Player R223</b>   ")
			if clean == "" {
				t.Error("expected non-empty sanitized nickname")
			}
			dedup := room.deduplicateName("UserR223")
			if dedup == "" {
				t.Error("expected deduplicated name")
			}
			_ = clampAnswerText("   r223 answer test   ")
			_ = questionDuration(20)
			_ = applyPointsMultiplier(200, 1.25)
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

	payload, err := buildWebhookPayload("RM223", "Webhook Title R223", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
