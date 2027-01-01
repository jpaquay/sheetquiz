package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r185TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r185",
		Title:   "Hub R185 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R185?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR185CodeAndLimitsEdges(t *testing.T) {
	if !isSafeLookupCode("ROOM12") {
		t.Error("expected true for safe lookup code ROOM12")
	}
	if isSafeLookupCode("room12") {
		t.Error("expected false for lowercase code")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code ABC234")
	}
	if IsValidRoomCode("ABC012") {
		t.Error("expected false for room code containing 0 or 1")
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 10)
	defer h.Close()
	if h.maxRooms != 10 {
		t.Errorf("maxRooms = %d, want 10", h.maxRooms)
	}
}

func TestHubR185ConcurrentRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r185TestQuiz()

	var wg sync.WaitGroup
	workers := 16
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
