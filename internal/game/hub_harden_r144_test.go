package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r144TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r144",
		Title:   "Hub R144 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R144?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR144RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  abc789  "); got != "ABC789" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC789'", got)
	}

	if IsValidRoomCode("ABC089") {
		t.Error("expected false for room code with 0")
	}
	if IsValidRoomCode("ABC189") {
		t.Error("expected false for room code with 1")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code 'ABC234'")
	}
}

func TestHubR144ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 150)
	defer h.Close()

	quiz := r144TestQuiz()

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

	time.Sleep(20 * time.Millisecond)
	_ = h.SweepExpired()
}
