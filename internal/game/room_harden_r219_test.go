package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r219TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r219",
		Title:          "Room Harden R219 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R219 Q1", Options: []string{"Choice1", "Choice2"}, CorrectIndex: 1, TimeSec: 12},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R219 Q2", AcceptedAnswers: []string{"219"}, Tolerance: 0.1, TimeSec: 12},
		},
	}
}

func TestRoomHardenR219Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM219", r219TestQuizSpec())
	room.SetMaxPlayers(80)
	if room.maxPlayersLimit() != 80 {
		t.Errorf("expected max players limit 80, got %d", room.maxPlayersLimit())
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

			clean := sanitizeNickname("   <b>User R219</b>   ")
			if clean == "" {
				t.Error("expected non-empty sanitized nickname")
			}
			dedup := room.deduplicateName("PlayerR219")
			if dedup == "" {
				t.Error("expected deduplicated name")
			}
			_ = clampAnswerText("   r219 answer text   ")
			_ = questionDuration(18)
			_ = applyPointsMultiplier(150, 1.2)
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

	payload, err := buildWebhookPayload("RM219", "Webhook Title R219", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
