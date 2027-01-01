package game

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestRoomHardenR110LifecycleAndConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Question 1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 5},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Question 2", Options: []string{"C", "D"}, CorrectIndex: 1, TimeSec: 5},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r110-sheet",
		Title:          "R110 Room Harden Quiz",
		Lang:           "en",
		DefaultTimeSec: 5,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R110RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const players = 10
	const loops = 5

	for i := 0; i < players; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("User%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}
			c := &ClientConn{
				ID:     p.ID,
				Conn:   &websocket.Conn{},
				SendCh: make(chan []byte, 16),
			}
			if room.Register(c) {
				defer room.Unregister(c)
			}

			for l := 0; l < loops; l++ {
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
				_ = room.ConfigureRoom(ctx, nil, nil, "en")
			}
		}(i)
	}
	wg.Wait()
}
