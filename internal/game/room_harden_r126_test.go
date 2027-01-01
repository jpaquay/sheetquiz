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

func TestRoomHardenR126LifecycleAndConcurrentRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R126 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 8},
		{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R126 Q2", AcceptedAnswers: []string{"42"}, Tolerance: 0.1, TimeSec: 8},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r126-room",
		Title:          "R126 Room Harden Quiz",
		Lang:           "en",
		DefaultTimeSec: 8,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R126RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clientCount = 25
	const loops = 6

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			playerName := fmt.Sprintf("PlayerR126-%02d", idx)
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
				_ = room.ConfigureRoom(ctx, boolPtr(idx%2 == 0), intPtr(5+idx%3), "en")
				_, _, _ = room.PlayerSession(ctx, p.ID)
			}
		}(i)
	}
	wg.Wait()
}

func TestRoomHardenR126ConcurrentInboundAndScoringEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R126 Inbound Q", Options: []string{"X", "Y"}, CorrectIndex: 0, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r126-inbound",
		Title:          "R126 Inbound Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "standard",
		Questions:      qs,
	}

	room := NewRoom("R126IN", quiz)
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "InbounderR126")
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
