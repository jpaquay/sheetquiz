package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r156TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r156",
		Title:   "Hub R156 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R156?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR156RoomCodeAndValidationEdges(t *testing.T) {
	if got := NormalizeRoomCode("  qwe789zxc  "); got != "QWE789ZXC" {
		t.Errorf("NormalizeRoomCode = %q, want 'QWE789ZXC'", got)
	}

	if !IsValidRoomCode("DEF456") {
		t.Error("expected true for valid room code 'DEF456'")
	}
	if IsValidRoomCode("DEF000") {
		t.Error("expected false for room code containing 0")
	}
}

func TestHubR156ConcurrentLoadAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 300)
	defer h.Close()

	quiz := r156TestQuiz()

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
