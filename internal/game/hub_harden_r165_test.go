package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r165TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r165",
		Title:   "Hub R165 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R165?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR165RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  xyz789  "); got != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ789'", got)
	}

	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code 'XYZ789'")
	}
	if IsValidRoomCode("XYZ000") {
		t.Error("expected false for room code containing invalid chars/zeros")
	}
}

func TestHubR165ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 300)
	defer h.Close()

	quiz := r165TestQuiz()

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
