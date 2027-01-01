package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r189TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r189",
		Title:   "Hub R189 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R189?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR189CodeAndLimits(t *testing.T) {
	if !isSafeLookupCode("ROOM99") {
		t.Error("expected true for safe lookup code ROOM99")
	}
	if !IsValidRoomCode("ABC234") {
		t.Error("expected true for valid room code ABC234")
	}

	h := NewHubWithMaxRooms(time.Minute, time.Second, 5)
	defer h.Close()
	if h.maxRooms != 5 {
		t.Errorf("maxRooms = %d, want 5", h.maxRooms)
	}
}

func TestHubR189ConcurrentRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r189TestQuiz()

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
}
