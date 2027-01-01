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

func r154TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r154",
		Title:          "Room Harden R154 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R154 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R154 Q2", AcceptedAnswers: []string{"154.0"}, Tolerance: 0.05, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R154 Q3", AcceptedAnswers: []string{"r154test", "harden"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR154LifecycleAndBroadcasting(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R154RM", r154TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	waitForRead := false
	practiceCount := 2
	if err := room.ConfigureRoom(ctx, &waitForRead, &practiceCount, "en"); err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	p, err := room.JoinPlayer(ctx, "PlayerR154")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	c := &ClientConn{
		ID:     p.ID,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 8),
	}
	if !room.Register(c) {
		t.Error("expected Register to succeed")
	}

	info, err := room.Info(ctx)
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}
	if info.RoomCode != "R154RM" {
		t.Errorf("room code = %q, want R154RM", info.RoomCode)
	}

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Errorf("Standings failed: %v", err)
	}
	if len(standings) == 0 {
		t.Error("expected non-empty standings")
	}

	room.Unregister(c)
	c.closeSend()
}

func TestRoomHardenR154ConcurrentJoinsAndUpdates(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R154CC", r154TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	workers := 25
	iterations := 20

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("UserR154-%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}

			for l := 0; l < iterations; l++ {
				_, _, _ = room.JoinOrReclaimPlayer(ctx, name, p.ID)
				_, _, _ = room.PlayerSession(ctx, p.ID)
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
			}
		}(i)
	}
	wg.Wait()
}
