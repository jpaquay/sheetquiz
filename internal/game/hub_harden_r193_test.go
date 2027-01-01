package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r193TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r193-abc",
		Title:   "Hub R193 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R193?",
				Options:      []string{"Choice A", "Choice B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR193CodeValidationAndLimits(t *testing.T) {
	if !isSafeLookupCode("ROOM193") {
		t.Error("expected true for safe lookup code ROOM193")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code ABC234")
	}
	if IsValidRoomCode("INVALID") {
		t.Error("expected false for invalid room code length")
	}

	norm := NormalizeRoomCode("  abc234  ")
	if norm != "ABC234" {
		t.Errorf("NormalizeRoomCode = %q, want ABC234", norm)
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 10)
	defer h.Close()
	if h.maxRooms != 10 {
		t.Errorf("maxRooms = %d, want 10", h.maxRooms)
	}
}

func TestHubR193ConcurrentRoomsAndSweep(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r193TestQuiz()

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
}
