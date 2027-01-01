package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r227TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r227",
		Title:          "Room Harden R227 Quiz",
		Lang:           "en",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R227 Q1", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R227 Q2", AcceptedAnswers: []string{"227"}, Tolerance: 0.1, TimeSec: 15},
		},
	}
}

func TestRoomHardenR227Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM227", r227TestQuizSpec())
	room.SetMaxPlayers(150)
	if room.maxPlayersLimit() != 150 {
		t.Errorf("expected max players limit 150, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 5
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			clean := sanitizeNickname("   <b>Player R227</b>   ")
			if clean == "" {
				t.Error("expected non-empty sanitized nickname")
			}
			dedup := room.deduplicateName("UserR227")
			if dedup == "" {
				t.Error("expected deduplicated name")
			}
			_ = clampAnswerText("   r227 answer test   ")
			_ = questionDuration(25)
			_ = applyPointsMultiplier(250, 1.3)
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

	payload, err := buildWebhookPayload("RM227", "Webhook Title R227", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
