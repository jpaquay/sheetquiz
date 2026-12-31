package game

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR25ScoringAndConcurrentRace(t *testing.T) {
	t.Run("calculate_score_edges", func(t *testing.T) {
		score := CalculateScore("standard", time.Second, 5*time.Second, 3)
		if score <= 0 {
			t.Errorf("expected positive score, got %d", score)
		}

		scoreSpeed := CalculateScore("speed", time.Millisecond*500, 5*time.Second, 1)
		if scoreSpeed <= 0 {
			t.Errorf("expected positive speed score, got %d", scoreSpeed)
		}
	})

	t.Run("open_answer_correctness_edges", func(t *testing.T) {
		q := sheets.QuestionSpec{
			Type:   sheets.QuestionTypeText,
			Prompt: strings.Repeat("What is ", 2) + "Go?",
			AcceptedAnswers: []string{
				strings.Repeat("golang", 1),
				strings.Repeat("Go language", 1),
			},
		}

		if !IsOpenAnswerCorrect(q, "  GOLANG  ") {
			t.Error("expected correct for normalized open answer")
		}

		if IsOpenAnswerCorrect(q, "python") {
			t.Error("expected incorrect for wrong open answer")
		}
	})

	t.Run("hub_and_room_concurrent_stress", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		hub := NewHub(time.Minute, time.Second)
		defer hub.Close()

		room, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("failed to create room: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		room.Start(ctx)

		errCh := make(chan error, 10)
		for i := 0; i < 10; i++ {
			go func() {
				for j := 0; j < 20; j++ {
					_, ok := hub.GetRoom(room.Code)
					if !ok {
						errCh <- errors.New("room not found: " + room.Code)
						return
					}
					_ = room.ConnectedCount()
					room.SetMaxPlayers(50)
				}
				errCh <- nil
			}()
		}

		for i := 0; i < 10; i++ {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}

		room.Stop()
	})
}
