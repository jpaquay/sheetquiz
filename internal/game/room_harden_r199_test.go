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

func r199TestQuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r199",
		Title:          "Room Harden R199 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R199 Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R199 Q2", AcceptedAnswers: []string{"answer-r199"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR199Comprehensive(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM199", r199TestQuizSpec())
	room.SetMaxPlayers(35)
	if room.maxPlayersLimit() != 35 {
		t.Errorf("expected max players limit 35, got %d", room.maxPlayersLimit())
	}

	if err := room.SetWaitForRead(true); err != nil {
		t.Errorf("unexpected error setting wait for read: %v", err)
	}

	room.Start(ctx)
	defer room.Stop()

	// Configure room concurrently
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			waitForRead := idx%2 == 0
			practiceCount := 1
			_ = room.ConfigureRoom(ctx, &waitForRead, &practiceCount, "en")
		}(i)
	}
	wg.Wait()

	// Test Webhook Summary posting with test server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	standings, _ := room.Standings(ctx)
	room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "RM199", "Test Room", standings)

	// Test offline reclaim helper
	p1 := PlayerState{ID: "p1", Score: 100, Name: "Alice"}
	p2 := PlayerState{ID: "p2", Score: 150, Name: "Bob"}
	if isBetterOfflineReclaim(&p1, &p2) {
		t.Error("expected p1 not strictly better than p2 for offline reclaim")
	}

	// Concurrent client connection enqueues
	conn := &ClientConn{SendCh: make(chan []byte, 4)}
	var wgConn sync.WaitGroup
	for i := 0; i < 8; i++ {
		wgConn.Add(1)
		go func() {
			defer wgConn.Done()
			for k := 0; k < 10; k++ {
				conn.Enqueue([]byte("r199-payload"))
			}
		}()
	}
	wgConn.Wait()
	conn.closeSend()
}
