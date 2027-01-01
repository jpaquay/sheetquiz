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

func TestRoomHardenR118LifecycleAndRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R118 Q1", Options: []string{"OptA", "OptB"}, CorrectIndex: 0, TimeSec: 5},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r118-sheet-id",
		Title:          "R118 Harden Room Quiz",
		Lang:           "en",
		DefaultTimeSec: 5,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R118RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clientCount = 16
	const loops = 4

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			playerName := fmt.Sprintf("PlayerR118-%02d", idx)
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
				_ = room.ConfigureRoom(ctx, boolPtr(true), intPtr(3), "en")
				_, _, _ = room.PlayerSession(ctx, p.ID)
			}
		}(i)
	}
	wg.Wait()
}

func TestRoomHardenR118ConcurrentInboundMessages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R118 Q1", Options: []string{"Yes", "No"}, CorrectIndex: 0, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "r118-ans-sheet",
		Title:          "R118 Inbound Race Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R118IN", quiz)
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "InbounderR118")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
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
