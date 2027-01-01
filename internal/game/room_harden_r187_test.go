package game

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r187TestQuizRoom() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r187",
		Title:          "Room Harden R187 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R187 Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestRoomHardenR187EdgesAndConcurrency(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R187RM", r187TestQuizRoom())
	room.SetMaxPlayers(50)
	if room.maxPlayersLimit() != 50 {
		t.Errorf("expected max players limit 50, got %d", room.maxPlayersLimit())
	}

	room.SetMaxPlayers(-5) // invalid limit should be ignored
	if room.maxPlayersLimit() != 50 {
		t.Errorf("expected max players limit to remain 50, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Test ClientConn DroppedFrames, Enqueue, closeSend edges robustly under concurrency
	conn := &ClientConn{SendCh: make(chan []byte, 3)}
	var wgConn sync.WaitGroup
	for i := 0; i < 10; i++ {
		wgConn.Add(1)
		go func(idx int) {
			defer wgConn.Done()
			for j := 0; j < 5; j++ {
				conn.Enqueue([]byte("msg-r187"))
			}
		}(i)
	}
	wgConn.Wait()

	if conn.DroppedFrames() == 0 {
		t.Error("expected some dropped frames due to small channel capacity and high concurrency")
	}

	conn.closeSend()
	if conn.Enqueue([]byte("after-close")) {
		t.Error("expected enqueue on closed client conn to return false")
	}

	// Concurrent room player join & queries
	var wgRoom sync.WaitGroup
	workers := 12
	for i := 0; i < workers; i++ {
		wgRoom.Add(1)
		go func(id int) {
			defer wgRoom.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "ParticipantR187")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _, _ = room.JoinOrReclaimPlayer(pCtx, "ParticipantR187", pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Standings(pCtx)
				_, _ = room.Info(pCtx)
			}
		}(i)
	}
	wgRoom.Wait()
}
