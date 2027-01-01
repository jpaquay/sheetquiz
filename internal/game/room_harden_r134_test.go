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

func TestRoomHardenR134LifecycleAndConcurrentRPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R134 Room Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 10},
		{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R134 Room Q2", AcceptedAnswers: []string{"500"}, Tolerance: 0.1, TimeSec: 10},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r134-room",
		Title:          "R134 Room Harden Quiz",
		Lang:           "en",
		DefaultTimeSec: 10,
		ScoringMode:    "speed",
		Questions:      qs,
	}

	room := NewRoom("R134RM", quiz)
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clientCount = 30
	const loops = 8

	for i := 0; i < clientCount; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			playerName := fmt.Sprintf("PlayerR134-%02d", idx)
			p, err := room.JoinPlayer(ctx, playerName)
			if err != nil {
				return
			}
			c := &ClientConn{
				ID:     p.ID,
				Conn:   &websocket.Conn{},
				SendCh: make(chan []byte, 64),
			}
			if room.Register(c) {
				defer room.Unregister(c)
			}

			for l := 0; l < loops; l++ {
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
				_ = room.ConfigureRoom(ctx, boolPtr(idx%2 == 0), intPtr(4+idx%5), "en")
				_, _, _ = room.PlayerSession(ctx, p.ID)
			}
		}(i)
	}
	wg.Wait()
}

func TestRoomHardenR134ConcurrentInboundAndScoringEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	qs := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R134 Inbound Q", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 12},
	}
	quiz := &sheets.QuizSpec{
		SheetID:        "sheet-r134-inbound",
		Title:          "R134 Inbound Quiz",
		Lang:           "en",
		DefaultTimeSec: 12,
		ScoringMode:    "standard",
		Questions:      qs,
	}

	room := NewRoom("R134IN", quiz)
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "InbounderR134")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 35; i++ {
		wg.Add(1)
		go func(choice int) {
			defer wg.Done()
			msg := InboundMsg{
				Type:     "answer",
				PlayerID: p.ID,
				Choice:   choice % 2,
			}
			room.SendInbound(msg)
			_, _, _ = room.PlayerSession(ctx, p.ID)
			_, _ = room.Standings(ctx)
		}(i)
	}
	wg.Wait()
}
