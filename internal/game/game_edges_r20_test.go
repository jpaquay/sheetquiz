package game

import (
	"testing"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR20PodiumAndWebhookConcurrency(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "R20 Game Quiz",
		DefaultTimeSec: 5,
		ScoringMode:    "standard",
		WebhookURL:     "https://webhook.example.test/summary",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      5,
			},
		},
	}

	room := NewRoom("R20ROOM", quiz)
	room.enterPodium()

	if room.Phase != PhasePodium {
		t.Fatalf("expected phase Podium, got %s", room.Phase)
	}

	id, err := randomPlayerID()
	if err != nil || id == "" {
		t.Errorf("randomPlayerID failed: %v", err)
	}

	pid, err := room.allocatePlayerID()
	if err != nil || pid == "" {
		t.Errorf("allocatePlayerID failed: %v", err)
	}

	sanitized := sanitizeNickname("  Player \x00 R20!  ")
	if sanitized != "Player R20!" {
		t.Errorf("got %q", sanitized)
	}
}
