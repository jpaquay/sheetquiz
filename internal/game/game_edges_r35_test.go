package game

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR35HubAndRoomAdvancedRace(t *testing.T) {
	t.Run("hub_max_rooms_and_concurrent_lookup", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		quiz.Title = strings.Repeat("R35-Hub-Quiz", 2)
		hub := NewHubWithMaxRooms(time.Second, time.Millisecond*50, 3)
		defer hub.Close()

		room1, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 1: %v", err)
		}
		room2, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 2: %v", err)
		}
		room3, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 3: %v", err)
		}

		// 4th should fail maxRooms
		_, err = hub.CreateRoom(quiz)
		if err == nil {
			t.Error("expected error exceeding max rooms")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		room1.Start(ctx)
		room2.Start(ctx)
		room3.Start(ctx)

		var wg sync.WaitGroup
		errCh := make(chan error, 16)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				prefix := strings.Repeat("Worker", idx+1)
				for j := 0; j < 25; j++ {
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
					_ = hub.SweepExpired()
				}
				errCh <- nil
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatal(err)
			}
		}

		room1.Stop()
		room2.Stop()
		room3.Stop()
	})

	t.Run("webhook_summary_and_scoring_edges", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		quiz.Title = strings.Repeat("R35-Webhook", 1)
		hub := NewHub(time.Second, time.Millisecond*50)
		defer hub.Close()

		room, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom failed: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		room.Start(ctx)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()

		standings := []PlayerState{
			{ID: "p1", PublicID: "pub1", Name: strings.Repeat("Alice", 2), Score: 100, Connected: true},
			{ID: "p2", PublicID: "pub2", Name: strings.Repeat("Bob", 2), Score: 80, Connected: false},
		}

		payload, err := buildWebhookPayload(room.Code, quiz.Title, standings)
		if err != nil {
			t.Fatalf("buildWebhookPayload error: %v", err)
		}
		if len(payload) == 0 {
			t.Error("expected non-empty webhook payload")
		}

		room.postWebhookSummary(ts.URL, room.Code, quiz.Title, standings)

		s := CalculateScore(strings.Repeat("speed", 1), 2*time.Second, 10*time.Second, 5)
		if s <= 0 {
			t.Errorf("expected positive score, got %d", s)
		}

		room.Stop()
	})
}
