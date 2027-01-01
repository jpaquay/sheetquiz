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

func TestRoomHardenR122LifecycleAndRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R122 Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 5},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r122-room",
		Title:          "R122 Room Harden Quiz",
		Lang:           "en",
		DefaultTimeSec: 5,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R122RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clientCount = 20
	const loops = 5

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			playerName := fmt.Sprintf("PlayerR122-%02d", idx)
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
				_ = room.ConfigureRoom(ctx, boolPtr(true), intPtr(4), "en")
				_, _, _ = room.PlayerSession(ctx, p.ID)
			}
		}(i)
	}
	wg.Wait()
}

func TestRoomHardenR122ConcurrentInboundMessages(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R122 Q2", Options: []string{"True", "False"}, CorrectIndex: 0, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r122-inbound",
		Title:          "R122 Inbound Race Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions:      qs,
	}

	room := NewRoom("R122IN", quiz)
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "InbounderR122")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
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
