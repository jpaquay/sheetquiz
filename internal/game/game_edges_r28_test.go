package game

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR28ScoringAndRace(t *testing.T) {
	t.Run("score_calculation_boundaries", func(t *testing.T) {
		modes := []string{"standard", "speed", "classic", strings.Repeat("custom", 1)}
		for _, m := range modes {
			s := CalculateScore(m, time.Second, time.Minute, 5)
			if s < 0 {
				t.Errorf("expected non-negative score for mode %q, got %d", m, s)
			}
		}

		// Zero or negative elapsed
		sZero := CalculateScore("standard", 0, time.Minute, 3)
		if sZero <= 0 {
			t.Error("expected positive score for zero elapsed time")
		}

		sOver := CalculateScore("speed", 2*time.Minute, time.Minute, 10)
		if sOver < 0 {
			t.Errorf("expected non-negative score when elapsed > duration, got %d", sOver)
		}
	})

	t.Run("hub_room_concurrent_race_edges", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		hub := NewHub(time.Second, time.Millisecond*500)
		defer hub.Close()

		room, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		room.Start(ctx)

		errCh := make(chan error, 20)
		for i := 0; i < 15; i++ {
			go func(workerID int) {
				prefix := strings.Repeat("P", workerID%3+1)
				for j := 0; j < 30; j++ {
					_, ok := hub.GetRoom(room.Code)
					if !ok {
						errCh <- errors.New("room not found: " + room.Code)
						return
					}
					_ = room.ConnectedCount()
					_, _ = room.Info(ctx)
					room.SetMaxPlayers(100 + workerID)
					_ = prefix
				}
				errCh <- nil
			}(i)
		}

		for i := 0; i < 15; i++ {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}

		room.Stop()
	})
}
