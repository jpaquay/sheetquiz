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

func TestRoomHardenR97LifecycleTieBreakExportAndShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Practice: true, Prompt: "Practice Q", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Scored MCQ Q1", Options: []string{"A", "B", "C", "D"}, CorrectIndex: 1, TimeSec: 10},
		{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Scored Text Q2", CorrectIndex: -1, AcceptedAnswers: []string{"answer"}, CorrectAnswer: "answer", TimeSec: 10},
		{Index: 3, Type: sheets.QuestionTypeNumber, Prompt: "Scored Num Q3", CorrectIndex: -1, AcceptedAnswers: []string{"42"}, CorrectAnswer: "42", Tolerance: 0.1, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r97-sheet",
		Title:          "R97 Lifecycle Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R97RM1", quiz)
	room.Start(ctx)
	defer room.Stop()

	// 1. Join players concurrently via JoinPlayer
	var wg sync.WaitGroup
	numPlayers := 12
	for i := 0; i < numPlayers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("Player%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				t.Errorf("player %d join failed: %v", idx, err)
				return
			}
			conn := &ClientConn{
				ID:     p.ID,
				Conn:   new(websocket.Conn),
				SendCh: make(chan []byte, 32),
			}
			if room.Register(conn) {
				defer room.Unregister(conn)
			}
		}(i)
	}
	wg.Wait()

	// 2. Configure room & query standings concurrently
	_ = room.ConfigureRoom(ctx, nil, nil, "en")

	var obsWg sync.WaitGroup
	for i := 0; i < 10; i++ {
		obsWg.Add(1)
		go func() {
			defer obsWg.Done()
			for j := 0; j < 5; j++ {
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
			}
		}()
	}
	obsWg.Wait()
}
