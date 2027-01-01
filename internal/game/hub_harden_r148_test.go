package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r148TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r148",
		Title:   "Hub R148 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R148?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR148RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  xyz999  "); got != "XYZ999" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ999'", got)
	}

	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code 'ABC234'")
	}
	if IsValidRoomCode("ABC000") {
		t.Error("expected false for room code containing 0")
	}
	if IsValidRoomCode("ABC111") {
		t.Error("expected false for room code containing 1")
	}
}

func TestHubR148ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 200)
	defer h.Close()

	quiz := r148TestQuiz()

	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room, err := h.CreateRoom(quiz)
			if err != nil {
				return
			}
			if room != nil {
				_, _ = h.GetRoom(room.Code)
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()

	time.Sleep(15 * time.Millisecond)
	_ = h.SweepExpired()
}
