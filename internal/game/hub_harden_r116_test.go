package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r116TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r116",
		Title:   "Hub R116 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR116RoomCodeValidationAndEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc1234  "); got != "ABC1234" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC1234'", got)
	}

	// 0/O or 1/I/L are excluded from roomCodeAlphabet
	if IsValidRoomCode("ABC0EF") {
		t.Error("expected false for room code containing 0")
	}
	if IsValidRoomCode("ABC1EF") {
		t.Error("expected false for room code containing 1")
	}
	if !IsValidRoomCode("ABC2DE") {
		t.Error("expected true for valid room code 'ABC2DE'")
	}

	h := NewHubWithMaxRooms(0, 0, 0)
	if h == nil {
		t.Error("NewHubWithMaxRooms returned nil for zero parameters")
	} else {
		h.Close()
	}
}

func TestHubR116ConcurrentCRUDAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(5*time.Millisecond, 2*time.Millisecond, 100)
	defer h.Close()

	quiz := r116TestQuiz()

	var wg sync.WaitGroup
	workers := 25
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
