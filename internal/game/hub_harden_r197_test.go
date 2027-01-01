package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r197TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r197-xyz",
		Title:   "Hub R197 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R197?",
				Options:      []string{"Option 1", "Option 2"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR197ValidationAndLimits(t *testing.T) {
	if !isSafeLookupCode("ROOM197") {
		t.Error("expected true for safe lookup code ROOM197")
	}
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code XYZ789")
	}
	if IsValidRoomCode("BADCODE") {
		t.Error("expected false for invalid room code")
	}

	norm := NormalizeRoomCode("  xyz789  ")
	if norm != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want XYZ789", norm)
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 5)
	defer h.Close()
	if h.maxRooms != 5 {
		t.Errorf("maxRooms = %d, want 5", h.maxRooms)
	}
}

func TestHubR197ConcurrentStressAndCleanup(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r197TestQuiz()

	var wg sync.WaitGroup
	workers := 30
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
