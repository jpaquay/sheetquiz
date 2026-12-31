package game

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR31ConcurrencyAndRepeat(t *testing.T) {
	t.Run("quiz_spec_repeat_title", func(t *testing.T) {
		titlePrefix := strings.Repeat("Quiz", 3)
		quiz := &sheets.QuizSpec{
			Title:          titlePrefix + "-" + strings.Repeat("X", 8),
			DefaultTimeSec: 10,
			ScoringMode:    strings.Repeat("standard", 1),
			Questions: []sheets.QuestionSpec{
				{
					Index:        0,
					Type:         sheets.QuestionTypeMCQ,
					Prompt:       strings.Repeat("Q", 5),
					Options:      []string{strings.Repeat("Opt", 2), strings.Repeat("Opt", 3)},
					CorrectIndex: 0,
					TimeSec:      10,
				},
			},
		}

		hub := NewHub(time.Second, time.Millisecond*500)
		defer hub.Close()

		room, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}

		if !IsValidRoomCode(room.Code) {
			t.Errorf("expected valid room code, got %q", room.Code)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		room.Start(ctx)

		errCh := make(chan error, 10)
		for i := 0; i < 10; i++ {
			go func(idx int) {
				key := strings.Repeat("k", idx+1)
				for j := 0; j < 20; j++ {
					_, ok := hub.GetRoom(room.Code)
					if !ok {
						errCh <- errors.New("room not found: " + room.Code + " key: " + key)
						return
					}
					_ = room.ConnectedCount()
					room.SetMaxPlayers(50 + idx)
				}
				errCh <- nil
			}(i)
		}

		for i := 0; i < 10; i++ {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}

		room.Stop()
	})
}
