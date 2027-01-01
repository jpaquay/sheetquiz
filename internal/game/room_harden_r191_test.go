package game

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r191TestQuizRoom() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r191",
		Title:          "Room Harden R191 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R191 Q1", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R191 Q2", AcceptedAnswers: []string{"answer-r191"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR191ConcurrencyAndEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R191RM", r191TestQuizRoom())
	room.SetMaxPlayers(30)
	if room.maxPlayersLimit() != 30 {
		t.Errorf("expected max players limit 30, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Stress test ClientConn DroppedFrames, Enqueue, and closeSend under race detector
	conn := &ClientConn{SendCh: make(chan []byte, 2)}
	var wgConn sync.WaitGroup
	for i := 0; i < 8; i++ {
		wgConn.Add(1)
		go func() {
			defer wgConn.Done()
			for j := 0; j < 10; j++ {
				conn.Enqueue([]byte("payload-r191"))
			}
		}()
	}
	wgConn.Wait()

	if conn.DroppedFrames() == 0 {
		t.Error("expected non-zero dropped frames under high concurrency with small channel buffer")
	}

	conn.closeSend()
	if conn.Enqueue([]byte("post-close")) {
		t.Error("expected Enqueue after closeSend to return false")
	}

	// Concurrent player actions & room queries
	var wgRoom sync.WaitGroup
	for i := 0; i < 10; i++ {
		wgRoom.Add(1)
		go func(id int) {
			defer wgRoom.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "ParticipantR191")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _, _ = room.JoinOrReclaimPlayer(pCtx, "ParticipantR191", pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Standings(pCtx)
				_, _ = room.Info(pCtx)
			}
		}(i)
	}
	wgRoom.Wait()
}
