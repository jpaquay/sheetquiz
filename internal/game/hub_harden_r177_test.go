package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r177TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r177",
		Title:   "Hub R177 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R177?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR177RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  xyz789  "); got != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ789'", got)
	}

	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code 'XYZ789'")
	}
	if IsValidRoomCode("XYZ078") {
		t.Error("expected false for room code with 0")
	}
	if IsValidRoomCode("XYZ178") {
		t.Error("expected false for room code with 1")
	}
	if IsValidRoomCode("") {
		t.Error("expected false for empty room code")
	}
}

func TestHubR177ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 500)
	defer h.Close()

	quiz := r177TestQuiz()

	var wg sync.WaitGroup
	workers := 32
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

	time.Sleep(20 * time.Millisecond)
	_ = h.SweepExpired()
}
