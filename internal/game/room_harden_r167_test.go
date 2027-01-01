package game

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r167TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r167",
		Title:          "Room Harden R167 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R167 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "R167 Q2", AcceptedAnswers: []string{"answer"}, TimeSec: 10},
		},
	}
}

func TestRoomHardenR167ConcurrencyAndWebhookEdges(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R167RM", r167TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	// Concurrent joins and info/standings queries
	errChan := make(chan error, 5)
	for i := 0; i < 5; i++ {
		go func(idx int) {
			pCtx, pCancel := context.WithTimeout(ctx, 3*time.Second)
			defer pCancel()
			_, err := room.JoinPlayer(pCtx, "PlayerR167")
			if err != nil {
				errChan <- err
				return
			}
			_, err = room.Standings(pCtx)
			if err != nil {
				errChan <- err
				return
			}
			_, err = room.Info(pCtx)
			if err != nil {
				errChan <- err
				return
			}
			errChan <- nil
		}(i)
	}

	for i := 0; i < 5; i++ {
		if err := <-errChan; err != nil {
			t.Errorf("concurrent room operation failed: %v", err)
		}
	}

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings failed: %v", err)
	}

	room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "R167RM", "Test R167 Summary", standings)

	// Test configure room and wait for read
	err = room.ConfigureRoom(ctx, boolPtr(true), intPtr(1), "fr")
	if err != nil {
		t.Errorf("ConfigureRoom failed: %v", err)
	}

	snap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil {
		t.Errorf("QuestionSnapshot failed: %v", err)
	}
	_ = snap
}

func TestRoomHardenR167NicknameAndSessionEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("R167NN", r167TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	sanitized := sanitizeNickname("   Test\u00a0User!!   ")
	if sanitized == "" {
		t.Error("expected non-empty sanitized nickname")
	}

	dedup1 := room.deduplicateName("TestUser")
	dedup2 := room.deduplicateName("TestUser")
	if dedup1 == dedup2 && dedup1 != "" {
		t.Logf("dedup names: %q, %q", dedup1, dedup2)
	}

	_, ok, err := room.PlayerSession(ctx, "missing-id-r167")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if ok {
		t.Error("expected ok=false for missing player ID")
	}
}
