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

func r150TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r150",
		Title:          "Room Harden R150 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R150 Q1", Options: []string{"One", "Two", "Three"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R150 Q2", AcceptedAnswers: []string{"150.0"}, Tolerance: 0.1, TimeSec: 10},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "R150 Q3", AcceptedAnswers: []string{"round150", "harden"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR150ConfigurationAndAsyncSnapshots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R150RM", r150TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	waitForRead := true
	practiceCount := 3
	err := room.ConfigureRoom(ctx, &waitForRead, &practiceCount, "fr")
	if err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	if err := room.SetWaitForRead(false); err != nil {
		t.Errorf("SetWaitForRead failed: %v", err)
	}

	p, err := room.JoinPlayer(ctx, "PlayerR150")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	c := &ClientConn{
		ID:     p.ID,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 4),
	}
	if !room.Register(c) {
		t.Error("expected Register to succeed")
	}

	snap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil {
		t.Errorf("QuestionSnapshot failed: %v", err)
	}
	if snap.Index != 0 {
		t.Errorf("snapshot index = %d, want 0", snap.Index)
	}

	room.Unregister(c)
	c.closeSend()
}

func TestRoomHardenR150ConcurrentMutationsAndReclaims(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	room := NewRoom("R150CC", r150TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	var wg sync.WaitGroup
	workers := 30
	iterations := 20

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("UserR150-%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				return
			}

			for l := 0; l < iterations; l++ {
				_, _, _ = room.JoinOrReclaimPlayer(ctx, name, p.ID)
				_, _, _ = room.PlayerSession(ctx, p.ID)
				_, _ = room.Standings(ctx)
				_, _ = room.Info(ctx)
				_ = room.LastActivity()
				_ = room.ConnectedCount()

				_ = room.SendInbound(InboundMsg{
					Type:          "answer",
					PlayerID:      p.ID,
					QuestionIndex: 1,
					Text:          "150.0",
				})
			}
		}(i)
	}
	wg.Wait()
}
