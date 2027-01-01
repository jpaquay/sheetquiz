package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r235TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r235",
		Title:          "Room Harden R235 Quiz",
		Lang:           "en",
		DefaultTimeSec: 45,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R235 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 2, TimeSec: 25},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R235 Q2", AcceptedAnswers: []string{"235", "235.5"}, Tolerance: 0.05, TimeSec: 25},
		},
	}
}

func TestRoomHardenR235Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	room := NewRoom("RM235", r235TestQuizSpec())
	room.SetMaxPlayers(150)
	if room.maxPlayersLimit() != 150 {
		t.Errorf("expected max players limit 150, got %d", room.maxPlayersLimit())
	}

	cleanInit := sanitizeNickname("   <b>Participant R235</b>   ")
	if cleanInit == "" {
		t.Error("expected non-empty sanitized nickname")
	}
	dedupInit := room.deduplicateName("UserR235")
	if dedupInit == "" {
		t.Error("expected deduplicated name")
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 15
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			_ = clampAnswerText("   r235 concurrent text check   ")
			_ = questionDuration(35)
			_ = applyPointsMultiplier(400, 1.25)

			_, _ = room.JoinPlayer(ctx, "UserR235")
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

	payload, err := buildWebhookPayload("RM235", "Webhook R235 Title", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
