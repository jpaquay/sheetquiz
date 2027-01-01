package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r152TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r152",
		Title:   "Hub R152 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R152?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR152RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc123xyz  "); got != "ABC123XYZ" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC123XYZ'", got)
	}

	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code 'XYZ789'")
	}
	if IsValidRoomCode("XYZ0OO") {
		t.Error("expected false for room code containing 0 or O confusion if strict")
	}
}

func TestHubR152ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 250)
	defer h.Close()

	quiz := r152TestQuiz()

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
