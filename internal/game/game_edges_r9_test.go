package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestR9GameConcurrentRoomHubAndScoringEdges(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "R9 Game Quiz",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hub := NewHubWithMaxRooms(5*time.Minute, time.Hour, 10)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("failed to create room: %v", err)
	}
	room.Start(ctx)
	defer room.Stop()

	info, err := room.Info(ctx)
	if err != nil {
		t.Fatalf("room info failed: %v", err)
	}
	roomCode := info.RoomCode

	var wg sync.WaitGroup
	const concurrentClients = 8

	for i := 0; i < concurrentClients; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p, err := room.JoinPlayer(ctx, "PlayerR9")
			if err != nil {
				return
			}
			for j := 0; j < 15; j++ {
				room.SendInbound(InboundMsg{
					PlayerID:      p.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: 0,
					Choice:        j % 2,
				})
			}
			_, _ = room.Standings(ctx)
			_, _ = room.Info(ctx)
			_, _ = hub.GetRoom(roomCode)
		}(i)
	}

	wg.Wait()

	hub.SweepExpired()
	if !IsValidRoomCode(roomCode) {
		t.Error("expected valid room code")
	}
}
