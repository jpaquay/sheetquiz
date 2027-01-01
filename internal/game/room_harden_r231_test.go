package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r231TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r231",
		Title:          "Room Harden R231 Quiz",
		Lang:           "en",
		DefaultTimeSec: 40,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R231 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R231 Q2", AcceptedAnswers: []string{"231", "231.0"}, Tolerance: 0.05, TimeSec: 20},
		},
	}
}

func TestRoomHardenR231Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	room := NewRoom("RM231", r231TestQuizSpec())
	room.SetMaxPlayers(200)
	if room.maxPlayersLimit() != 200 {
		t.Errorf("expected max players limit 200, got %d", room.maxPlayersLimit())
	}

	cleanInit := sanitizeNickname("   <b>Participant R231</b>   ")
	if cleanInit == "" {
		t.Error("expected non-empty sanitized nickname")
	}
	dedupInit := room.deduplicateName("UserR231")
	if dedupInit == "" {
		t.Error("expected deduplicated name")
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 1
			count := 10
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "fr")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			_ = clampAnswerText("   r231 concurrent text check   ")
			_ = questionDuration(30)
			_ = applyPointsMultiplier(300, 1.5)

			_, _ = room.JoinPlayer(ctx, "UserR231")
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

	payload, err := buildWebhookPayload("RM231", "Webhook R231 Title", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
