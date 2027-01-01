package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r128TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r128",
		Title:   "Hub R128 Quiz",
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

func TestHubR128RoomCodeAndHubEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc789  "); got != "ABC789" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC789'", got)
	}

	if IsValidRoomCode("ABC123") {
		t.Error("expected false for room code containing 1")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code 'ABC234'")
	}

	h := NewHub(10*time.Millisecond, 5*time.Millisecond)
	if h == nil {
		t.Error("NewHub returned nil")
	} else {
		h.Close()
	}
}

func TestHubR128ConcurrentCRUDAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 50)
	defer h.Close()

	quiz := r128TestQuiz()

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
