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

func r138TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r138",
		Title:          "Room Harden R138 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R138 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R138 Q2", AcceptedAnswers: []string{"100"}, Tolerance: 0.1, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R138 Q3", AcceptedAnswers: []string{"answer"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR138LifecycleAndConfiguration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R138RM", r138TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	room.SetMaxPlayers(50)
	if limit := room.maxPlayersLimit(); limit != 50 {
		t.Errorf("maxPlayersLimit = %d, want 50", limit)
	}

	if err := room.SetWaitForRead(true); err != nil {
		t.Errorf("SetWaitForRead failed: %v", err)
	}

	if err := room.ConfigureRoom(ctx, boolPtr(false), intPtr(3), "fr"); err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	info, err := room.Info(ctx)
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}
	if info.RoomCode != "R138RM" {
		t.Errorf("room code = %q, want 'R138RM'", info.RoomCode)
	}

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Errorf("Standings failed: %v", err)
	}
	if len(standings) != 0 {
		t.Errorf("expected 0 initial standings, got %d", len(standings))
	}

	snap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil {
		t.Errorf("QuestionSnapshot failed: %v", err)
	}
	if snap.Index != 0 {
		t.Errorf("QuestionSnapshot index = %d, want 0", snap.Index)
	}
}

func TestRoomHardenR138ConcurrentJoinsReclaimsAndRPCs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R138JC", r138TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const clients = 25
	const iterations = 10

	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("PlayerR138-%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}

			// Test cookie reclaim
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
					Choice:        1,
				})
				_ = room.SendInbound(InboundMsg{
					Type:          "nav",
					PlayerID:      p.ID,
					QuestionIndex: 1,
				})
			}
		}(i)
	}
	wg.Wait()
}
