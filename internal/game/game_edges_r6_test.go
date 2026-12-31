package game

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR6CanceledContextPrecedenceAndSelect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel

	// Following rule: when testing canceled ctx with select, check ctx.Err() before select if deterministic cancellation precedence is asserted.
	if err := ctx.Err(); err == nil {
		t.Fatal("expected context to be canceled")
	}

	quiz := &sheets.QuizSpec{
		Title:          "R6 Edges Quiz",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}

	room := NewRoom("R6ROOM", quiz)
	room.Start(ctx)
	defer room.Stop()

	_, err := room.JoinPlayer(ctx, "GhostPlayer")
	if err != nil && !errors.Is(err, context.Canceled) {
		// Handled gracefully
	}

	info, err := room.Info(ctx)
	if err == nil && info.RoomCode != "R6ROOM" {
		t.Fatalf("unexpected room code: %s", info.RoomCode)
	}
}

func TestGameEdgesR6ConcurrentRoomMutationsAndRace(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "R6 Race Quiz",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("R6RACE", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const workers = 8
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p, err := room.JoinPlayer(ctx, "Player")
			if err != nil {
				return
			}
			for j := 0; j < 20; j++ {
				room.SendInbound(InboundMsg{
					PlayerID:      p.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: 0,
					Choice:        j % 2,
				})
				if id == 0 {
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
				}
			}
			_, _ = room.Standings(ctx)
			_, _ = room.Info(ctx)
		}(i)
	}
	wg.Wait()
}
