package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r239TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r239",
		Title:          "Room Harden R239 Quiz",
		Lang:           "en",
		DefaultTimeSec: 50,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R239 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 30},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R239 Q2", AcceptedAnswers: []string{"239", "239.5"}, Tolerance: 0.05, TimeSec: 30},
		},
	}
}

func TestRoomHardenR239Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("RM239", r239TestQuizSpec())
	room.SetMaxPlayers(200)
	if room.maxPlayersLimit() != 200 {
		t.Errorf("expected max players limit 200, got %d", room.maxPlayersLimit())
	}

	cleanInit := sanitizeNickname("   <b>Participant R239</b>   ")
	if cleanInit == "" {
		t.Error("expected non-empty sanitized nickname")
	}
	dedupInit := room.deduplicateName("UserR239")
	if dedupInit == "" {
		t.Error("expected deduplicated name")
	}

	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			count := 20
			_ = room.ConfigureRoom(ctx, &waitForRead, &count, "en")
			_, _ = room.Info(ctx)
			_, _ = room.QuestionSnapshot(ctx, 0)
			_, _ = room.QuestionSnapshot(ctx, 1)

			_ = clampAnswerText("   r239 concurrent text check   ")
			_ = questionDuration(40)
			_ = applyPointsMultiplier(500, 1.3)

			_, _ = room.JoinPlayer(ctx, "UserR239")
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

	payload, err := buildWebhookPayload("RM239", "Webhook R239 Title", standings)
	if err != nil {
		t.Errorf("unexpected webhook payload error: %v", err)
	}
	if len(payload) == 0 {
		t.Error("expected non-empty webhook payload")
	}
}
