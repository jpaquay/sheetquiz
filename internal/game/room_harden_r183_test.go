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

func r183TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r183",
		Title:          "Room Harden R183 Quiz",
		Lang:           "en",
		DefaultTimeSec: 25,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R183 Q1", Options: []string{"Opt1", "Opt2"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R183 Q2", AcceptedAnswers: []string{"Answer183"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR183ComprehensiveAndConcurrency(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	room := NewRoom("R183RM", r183TestQuiz())
	room.SetMaxPlayers(30)
	if room.maxPlayersLimit() != 30 {
		t.Errorf("expected max players limit 30, got %d", room.maxPlayersLimit())
	}

	room.Start(ctx)
	defer room.Stop()

	// Test ClientConn DroppedFrames, Enqueue, closeSend edges
	conn := &ClientConn{SendCh: make(chan []byte, 2)}
	if !conn.Enqueue([]byte("frame1")) {
		t.Error("expected frame1 enqueue to succeed")
	}
	if !conn.Enqueue([]byte("frame2")) {
		t.Error("expected frame2 enqueue to succeed")
	}
	if conn.Enqueue([]byte("frame3")) {
		t.Error("expected frame3 enqueue on full chan to return false")
	}
	if conn.DroppedFrames() != 1 {
		t.Errorf("expected 1 dropped frame, got %d", conn.DroppedFrames())
	}
	conn.closeSend()
	if conn.Enqueue([]byte("frame4")) {
		t.Error("expected enqueue on closed conn to return false")
	}

	// Concurrent room operations
	var wg sync.WaitGroup
	workers := 15
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			defer pCancel()

			pState, err := room.JoinPlayer(pCtx, "ParticipantR183")
			if err == nil {
				_, _, _ = room.PlayerSession(pCtx, pState.ID)
				_, _, _ = room.JoinOrReclaimPlayer(pCtx, "ParticipantR183", pState.ID)
				_, _ = room.QuestionSnapshot(pCtx, 0)
				_, _ = room.Standings(pCtx)
				_, _ = room.Info(pCtx)
			}
		}(i)
	}
	wg.Wait()
}
