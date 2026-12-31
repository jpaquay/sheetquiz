package game

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR23HubAndRoomRace(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          strings.Repeat("Z", 10),
		DefaultTimeSec: 5,
		ScoringMode:    "standard",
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

	hub := NewHub(time.Minute, time.Second)
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("failed to create room: %v", err)
	}

	if !IsValidRoomCode(room.Code) {
		t.Errorf("expected valid room code, got %q", room.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	room.Start(ctx)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_, ok := hub.GetRoom(room.Code)
			if !ok {
				t.Errorf("failed to get room %s", room.Code)
			}
		}
	}()

	for i := 0; i < 50; i++ {
		room.SetMaxPlayers(i + 1)
		_ = room.ConnectedCount()
	}
	<-done

	room.Stop()
	hub.Close()
}
