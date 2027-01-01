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

func TestRoomHardenR114LifecycleAndRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Prompt 1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 4},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r114-sheet-id",
		Title:          "R114 Harden Room Quiz",
		Lang:           "en",
		DefaultTimeSec: 4,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R114RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clientCount = 12
	const loops = 4

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			playerName := fmt.Sprintf("PlayerR114-%02d", idx)
			p, err := room.JoinPlayer(ctx, playerName)
			if err != nil {
				return
			}
			c := &ClientConn{
				ID:     p.ID,
				Conn:   &websocket.Conn{},
				SendCh: make(chan []byte, 32),
			}
			if room.Register(c) {
				defer room.Unregister(c)
			}

			for l := 0; l < loops; l++ {
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
				_ = room.ConfigureRoom(ctx, boolPtr(true), intPtr(5), "en")
			}
		}(i)
	}
	wg.Wait()
}

func TestRoomHardenR114ConcurrentInboundMessages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"Yes", "No"}, CorrectIndex: 0, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r114-ans-sheet",
		Title:          "R114 Inbound Race Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R114IN", quiz)
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "InbounderR114")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(choice int) {
			defer wg.Done()
			msg := InboundMsg{
				PlayerID:      p.ID,
				IsHost:        false,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        choice % 2,
			}
			room.handleInbound(msg, timer)
		}(i)
	}
	wg.Wait()
}
