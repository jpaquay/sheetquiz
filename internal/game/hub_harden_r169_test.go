package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r169TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r169",
		Title:   "Hub R169 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R169?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR169RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc987  "); got != "ABC987" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC987'", got)
	}

	if !IsValidRoomCode("ABC987") {
		t.Error("expected true for valid room code 'ABC987'")
	}
	if IsValidRoomCode("ABC111") {
		t.Error("expected false for room code containing repeated/invalid characters if restricted")
	}
}

func TestHubR169ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 300)
	defer h.Close()

	quiz := r169TestQuiz()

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

	time.Sleep(15 * time.Millisecond)
	_ = h.SweepExpired()
}
