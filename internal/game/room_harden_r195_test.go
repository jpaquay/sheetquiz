package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r195TestQuizRoom() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r195",
		Title:          "Room Harden R195 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R195 Q1", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R195 Q2", AcceptedAnswers: []string{"target-r195"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR195RaceAndEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R195RM", r195TestQuizRoom())
	room.SetMaxPlayers(50)
	if room.maxPlayersLimit() != 50 {
		t.Errorf("expected max players limit 50, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Concurrently test ClientConn Enqueue & closeSend & dropped frames
	conn := &ClientConn{SendCh: make(chan []byte, 1)}
	var wgConn sync.WaitGroup
	for i := 0; i < 6; i++ {
		wgConn.Add(1)
		go func() {
			defer wgConn.Done()
			for j := 0; j < 15; j++ {
				conn.Enqueue([]byte("frame-r195"))
			}
		}()
	}
	wgConn.Wait()

	if conn.DroppedFrames() == 0 {
		t.Error("expected non-zero dropped frames with small channel buffer")
	}

	conn.closeSend()
	if conn.Enqueue([]byte("after-close")) {
		t.Error("expected false when Enqueue called after closeSend")
	}

	// Concurrent room operations
	var wgRoom sync.WaitGroup
	for i := 0; i < 12; i++ {
		wgRoom.Add(1)
		go func(id int) {
			defer wgRoom.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "PlayerR195")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _, _ = room.JoinOrReclaimPlayer(pCtx, "PlayerR195", pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Standings(pCtx)
				_, _ = room.Info(pCtx)
			}
		}(i)
	}
	wgRoom.Wait()
}
