package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r181TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r181",
		Title:   "Hub R181 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R181?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR181LookupCodeAndLimitsEdges(t *testing.T) {
	if !isSafeLookupCode("ABC123") {
		t.Error("expected true for safe code 'ABC123'")
	}
	if isSafeLookupCode("abc123") {
		t.Error("expected false for lowercase lookup code without normalization")
	}
	if isSafeLookupCode("ABC_123") {
		t.Error("expected false for code with underscore")
	}
	if isSafeLookupCode("") {
		t.Error("expected false for empty lookup code")
	}

	h := NewHubWithMaxRooms(0, 0, 0) // should fallback to defaults
	defer h.Close()
	if h.maxRooms != DefaultMaxRooms {
		t.Errorf("NewHubWithMaxRooms fallback maxRooms = %d, want %d", h.maxRooms, DefaultMaxRooms)
	}
}

func TestHubR181ConcurrentRoomAccessRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r181TestQuiz()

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
				_, _ = h.GetRoom("INVALID")
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()
}
