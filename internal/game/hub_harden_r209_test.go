package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r209TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r209-id",
		Title:   "Hub R209 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R209?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR209ValidationAndLimits(t *testing.T) {
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code XYZ789")
	}

	norm := NormalizeRoomCode("  xyz789  ")
	if norm != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want XYZ789", norm)
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 20)
	defer h.Close()
	if h.maxRooms != 20 {
		t.Errorf("maxRooms = %d, want 20", h.maxRooms)
	}
}

func TestHubR209ConcurrentStress(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r209TestQuiz()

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
