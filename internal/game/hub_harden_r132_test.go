package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r132TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r132",
		Title:   "Hub R132 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R132?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR132RoomCodeAndValidation(t *testing.T) {
	if got := NormalizeRoomCode("  xyz789  "); got != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ789'", got)
	}

	if IsValidRoomCode("ABC012") {
		t.Error("expected false for room code containing 0")
	}
	if IsValidRoomCode("ABC123") {
		t.Error("expected false for room code containing 1")
	}
	if IsValidRoomCode("ABCIOZ") {
		t.Error("expected false for room code containing I or O")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code 'ABC234'")
	}
}

func TestHubR132ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 100)
	defer h.Close()

	quiz := r132TestQuiz()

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

	time.Sleep(20 * time.Millisecond)
	_ = h.SweepExpired()
}
