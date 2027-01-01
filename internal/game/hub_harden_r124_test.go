package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r124TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r124",
		Title:   "Hub R124 Quiz",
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

func TestHubR124RoomCodeAndHubEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc1234  "); got != "ABC1234" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC1234'", got)
	}

	if IsValidRoomCode("ABC0EF") {
		t.Error("expected false for room code containing 0")
	}
	if IsValidRoomCode("ABC1EF") {
		t.Error("expected false for room code containing 1")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code 'ABC234'")
	}

	h := NewHubWithMaxRooms(-1, -1, 0)
	if h == nil {
		t.Error("NewHubWithMaxRooms returned nil")
	} else {
		h.Close()
	}
}

func TestHubR124ConcurrentCRUDAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(5*time.Millisecond, 2*time.Millisecond, 40)
	defer h.Close()

	quiz := r124TestQuiz()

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

	time.Sleep(10 * time.Millisecond)
	_ = h.SweepExpired()
}
