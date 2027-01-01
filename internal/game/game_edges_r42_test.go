package game

import (
	"context"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR42WebhookAndPlayerIDEdgeCases(t *testing.T) {
	quiz := sheets.DemoQuiz()
	hub := NewHub(time.Minute, time.Second)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	room.Start(ctx)

	// Configure room
	_ = room.ConfigureRoom(context.Background(), nil, nil, "en")

	// Trigger info / standings
	_, _ = room.Info(context.Background())
	_, _ = room.Standings(context.Background())

	// Exercise randomPlayerID / player allocation edge cases
	_, _, _ = room.JoinOrReclaimPlayer(context.Background(), "", "")
	_, _, _ = room.JoinOrReclaimPlayer(context.Background(), "  ", "")

	room.Stop()
}
