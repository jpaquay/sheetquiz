package game

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR33HubAndRoomRace(t *testing.T) {
	t.Run("hub_max_rooms_and_code_gen_edges", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		quiz.Title = strings.Repeat("R33-Quiz", 2)
		hub := NewHubWithMaxRooms(time.Second, time.Millisecond*100, 2)
		defer hub.Close()

		room1, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 1 failed: %v", err)
		}
		room2, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 2 failed: %v", err)
		}

		// Third room should fail due to maxRooms = 2
		_, err = hub.CreateRoom(quiz)
		if err == nil {
			t.Error("expected error when exceeding maxRooms, got nil")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		room1.Start(ctx)
		room2.Start(ctx)

		errCh := make(chan error, 10)
		for i := 0; i < 5; i++ {
			go func(idx int) {
				prefix := strings.Repeat("Code", idx+1)
				for j := 0; j < 15; j++ {
					_, ok := hub.GetRoom(room1.Code)
					if !ok {
						errCh <- errors.New("missing room 1: " + prefix)
						return
					}
					_, ok = hub.GetRoom(room2.Code)
					if !ok {
						errCh <- errors.New("missing room 2: " + prefix)
						return
					}
					_ = room1.ConnectedCount()
					_ = room2.ConnectedCount()
					room1.SetMaxPlayers(20 + idx)
					room2.SetMaxPlayers(20 + idx)
				}
				errCh <- nil
			}(i)
		}

		for i := 0; i < 5; i++ {
			if err := <-errCh; err != nil {
				t.Fatal(err)
			}
		}

		room1.Stop()
		room2.Stop()
	})

	t.Run("room_scoring_and_edge_actions", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		quiz.ScoringMode = strings.Repeat("speed", 1)
		hub := NewHub(time.Second, time.Millisecond*100)
		defer hub.Close()

		room, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		room.Start(ctx)

		if !IsValidRoomCode(room.Code) {
			t.Errorf("expected valid room code, got %q", room.Code)
		}
		if IsValidRoomCode(strings.Repeat("X", 5)) {
			t.Error("expected invalid short room code")
		}

		s := CalculateScore(strings.Repeat("speed", 1), 5*time.Second, 10*time.Second, 10)
		if s < 0 {
			t.Errorf("expected non-negative score, got %d", s)
		}

		room.Stop()
	})
}
