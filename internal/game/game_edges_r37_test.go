package game

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR37HubAndRoomLookupRace(t *testing.T) {
	quiz := sheets.DemoQuiz()
	quiz.Title = strings.Repeat("R37-Game-Quiz", 2)
	hub := NewHub(time.Second, time.Millisecond*50)
	defer hub.Close()

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	room.Start(ctx)

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			r, ok := hub.GetRoom(room.Code)
			if !ok || r == nil {
				t.Error("expected room via GetRoom")
				return
			}
			info, err := r.Info(context.Background())
			if err != nil {
				t.Errorf("room Info failed: %v", err)
			}
			if info.RoomCode == "" {
				t.Error("expected room code in info")
			}
		}(i)
	}
	wg.Wait()
	room.Stop()
}
