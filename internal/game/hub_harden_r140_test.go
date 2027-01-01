package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r140TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r140",
		Title:   "Hub R140 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R140?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR140RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  xyz123  "); got != "XYZ123" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ123'", got)
	}

	if IsValidRoomCode("ABC099") {
		t.Error("expected false for room code containing 0")
	}
	if IsValidRoomCode("ABC199") {
		t.Error("expected false for room code containing 1")
	}
	if IsValidRoomCode("ABCI99") {
		t.Error("expected false for room code containing I")
	}
	if IsValidRoomCode("ABCO99") {
		t.Error("expected false for room code containing O")
	}
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected true for valid room code 'XYZ789'")
	}
}

func TestHubR140ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 150)
	defer h.Close()

	quiz := r140TestQuiz()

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
