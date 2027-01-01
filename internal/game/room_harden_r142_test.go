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

func r142TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r142",
		Title:          "Room Harden R142 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R142 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R142 Q2", AcceptedAnswers: []string{"500"}, Tolerance: 0.1, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R142 Q3", AcceptedAnswers: []string{"correct"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR142LifecycleAndConfiguration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R142RM", r142TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	room.SetMaxPlayers(100)
	if limit := room.maxPlayersLimit(); limit != 100 {
		t.Errorf("maxPlayersLimit = %d, want 100", limit)
	}

	if err := room.SetWaitForRead(false); err != nil {
		t.Errorf("SetWaitForRead failed: %v", err)
	}

	if err := room.ConfigureRoom(ctx, boolPtr(true), intPtr(5), "en"); err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	info, err := room.Info(ctx)
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}
	if info.RoomCode != "R142RM" {
		t.Errorf("room code = %q, want 'R142RM'", info.RoomCode)
	}

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Errorf("Standings failed: %v", err)
	}
	if len(standings) != 0 {
		t.Errorf("expected 0 initial standings, got %d", len(standings))
	}
}

func TestRoomHardenR142ConcurrentJoinsReclaimsAndAnswers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R142JC", r142TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clients = 30
	const iterations = 10

	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("PlayerR142-%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}

			// Test cookie reclaim and session lookup
			_, _, _ = room.JoinOrReclaimPlayer(ctx, name, p.ID)
			_, _, _ = room.PlayerSession(ctx, p.ID)

			c := &ClientConn{
				ID:     p.ID,
				Conn:   &websocket.Conn{},
				SendCh: make(chan []byte, 32),
			}
			if room.Register(c) {
				defer room.Unregister(c)
			}

			for l := 0; l < iterations; l++ {
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
				_ = room.SendInbound(InboundMsg{
					Type:          "answer",
					PlayerID:      p.ID,
					QuestionIndex: 0,
					Choice:        0,
				})
				_ = room.SendInbound(InboundMsg{
					Type:          "nav",
					PlayerID:      p.ID,
					QuestionIndex: 2,
				})
			}
		}(i)
	}
	wg.Wait()
}
