package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r201TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r201-xyz",
		Title:   "Hub R201 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R201?",
				Options:      []string{"Choice A", "Choice B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR201ValidationAndLimits(t *testing.T) {
	if !isSafeLookupCode("ROOM201") {
		t.Error("expected true for safe lookup code ROOM201")
	}
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code XYZ789")
	}
	if IsValidRoomCode("BAD!CODE") {
		t.Error("expected false for invalid room code")
	}

	norm := NormalizeRoomCode("  xyz789  ")
	if norm != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want XYZ789", norm)
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 10)
	defer h.Close()
	if h.maxRooms != 10 {
		t.Errorf("maxRooms = %d, want 10", h.maxRooms)
	}
}

func TestHubR201ConcurrentStressAndCleanup(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r201TestQuiz()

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
}
