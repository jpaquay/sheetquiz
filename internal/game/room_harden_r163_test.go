package game

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r163TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-room-r163",
		Title:          "Room Harden R163 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "R163 Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 10},
			{Index: 1, Type: sheets.QuestionTypeNumber, Prompt: "R163 Q2", AcceptedAnswers: []string{"163.0"}, Tolerance: 0.1, TimeSec: 10},
		},
	}
}

func TestRoomHardenR163ClampAndWebhookEdges(t *testing.T) {
	rawText := "Hello\u00a0World\n\r\tTest R163 — Special Characters & Emoji 🚀"
	clamped := clampAnswerText(rawText)
	if clamped == "" {
		t.Error("expected non-empty clamped answer text")
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R163RM", r163TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "PlayerR163")
	if err != nil {
		t.Fatalf("JoinPlayer failed: %v", err)
	}

	standings, err := room.Standings(ctx)
	if err != nil {
		t.Fatalf("Standings failed: %v", err)
	}

	room.postWebhookSummaryWithClient(ts.Client(), ts.URL, "R163RM", "Test Title", standings)
	_ = p
}

func TestRoomHardenR163QuestionNavAndSessionEdges(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("R163NV", r163TestQuiz())
	room.Start(ctx)
	defer room.Stop()

	_, ok, err := room.PlayerSession(ctx, "nonexistent-player-id")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if ok {
		t.Error("expected ok=false for nonexistent player session")
	}

	nav, active := room.hostQuestionNav()
	if active < -1 {
		t.Errorf("invalid active question index: %d", active)
	}
	_ = nav
}
