package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r215TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r215",
		Title:          "Room Harden R215 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R215 Q1", Options: []string{"OptA", "OptB"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R215 Q2", AcceptedAnswers: []string{"42"}, Tolerance: 0.1, TimeSec: 10},
		},
	}
}

func TestRoomHardenR215Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM215", r215TestQuizSpec())
	room.SetMaxPlayers(75)
	if room.maxPlayersLimit() != 75 {
		t.Errorf("expected max players limit 75, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 4
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			clean := sanitizeNickname("   <b>Player R215</b>   ")
			if clean == "" {
				t.Error("expected non-empty sanitized nickname")
			}
			dedup := room.deduplicateName("User215")
			if dedup == "" {
				t.Error("expected deduplicated name")
			}
			_ = clampAnswerText("   r215 answer test   ")
			_ = questionDuration(15)
			_ = applyPointsMultiplier(100, 1.5)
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

	payload, err := buildWebhookPayload("RM215", "Webhook Title R215", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
