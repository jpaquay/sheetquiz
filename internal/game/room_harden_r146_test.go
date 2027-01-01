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

func r146TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r146",
		Title:          "Room Harden R146 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R146 Q1", Options: []string{"Alpha", "Beta", "Gamma"}, CorrectIndex: 1, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R146 Q2", AcceptedAnswers: []string{"750.0"}, Tolerance: 0.2, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R146 Q3", AcceptedAnswers: []string{"enterprise", "r146"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR146AdvancedLifecycleAndClientEviction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R146RM", r146TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	room.SetMaxPlayers(5)
	if limit := room.maxPlayersLimit(); limit != 5 {
		t.Errorf("maxPlayersLimit = %d, want 5", limit)
	}

	p1, err := room.JoinPlayer(ctx, "Player-A")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	c1 := &ClientConn{
		ID:     p1.ID,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 2),
	}
	if !room.Register(c1) {
		t.Error("expected Register to succeed")
	}

	for i := 0; i < 10; i++ {
		c1.Enqueue([]byte(fmt.Sprintf("msg-%d", i)))
	}
	if df := c1.DroppedFrames(); df == 0 {
		t.Error("expected dropped frames due to small SendCh buffer")
	}

	room.Unregister(c1)

	info, err := room.Info(ctx)
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}
	if info.RoomCode != "R146RM" {
		t.Errorf("room code = %q, want 'R146RM'", info.RoomCode)
	}
}

func TestRoomHardenR146ConcurrentReclaimsAndNormalize(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R146CN", r146TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	const workers = 25
	const iterations = 15

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("UserR146-%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}

			for l := 0; l < iterations; l++ {
				_, _, _ = room.JoinOrReclaimPlayer(ctx, name, p.ID)
				_, _, _ = room.PlayerSession(ctx, p.ID)
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)

				_ = room.SendInbound(InboundMsg{
					Type:          "answer",
					PlayerID:      p.ID,
					QuestionIndex: 0,
					Choice:        idx % 3,
				})
			}
		}(i)
	}
	wg.Wait()
}
