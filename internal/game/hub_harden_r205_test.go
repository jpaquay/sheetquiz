package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r205TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r205-id",
		Title:   "Hub R205 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R205?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR205ValidationAndLimits(t *testing.T) {
	if !isSafeLookupCode("XYZ789") {
		t.Error("expected true for safe lookup code XYZ789")
	}
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code XYZ789")
	}

	norm := NormalizeRoomCode("  xyz789  ")
	if norm != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want XYZ789", norm)
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 15)
	defer h.Close()
	if h.maxRooms != 15 {
		t.Errorf("maxRooms = %d, want 15", h.maxRooms)
	}
}

func TestHubR205ConcurrentStress(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r205TestQuiz()

	var wg sync.WaitGroup
	workers := 24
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
