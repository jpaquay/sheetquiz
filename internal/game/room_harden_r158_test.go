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

func r158TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r158",
		Title:          "Room Harden R158 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R158 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 2, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R158 Q2", AcceptedAnswers: []string{"158.0"}, Tolerance: 0.05, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R158 Q3", AcceptedAnswers: []string{"r158test", "harden158"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR158LifecycleAndAdminEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R158RM", r158TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	waitForRead := true
	practiceCount := 1
	if err := room.ConfigureRoom(ctx, &waitForRead, &practiceCount, "en"); err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	p, err := room.JoinPlayer(ctx, "PlayerR158")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	c := &ClientConn{
		ID:     p.ID,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 16),
	}
	if !room.Register(c) {
		t.Error("expected Register to succeed")
	}

	info, err := room.Info(ctx)
	if err != nil {
		t.Errorf("Info failed: %v", err)
	}
	if info.RoomCode != "R158RM" {
		t.Errorf("room code = %q, want R158RM", info.RoomCode)
	}

	if _, _, err := room.PlayerSession(ctx, p.ID); err != nil {
		t.Errorf("PlayerSession failed: %v", err)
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

func TestRoomHardenR158ConcurrentJoinsAndReclaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R158CC", r158TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	workers := 25
	iterations := 25

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("UserR158-%02d", idx)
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
