package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r217TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r217-id",
		Title:   "Hub R217 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R217?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR217CodeAndLookupEdges(t *testing.T) {
	code, err := generateRoomCode(6)
	if err != nil || len(code) != 6 {
		t.Errorf("generateRoomCode = %q, err %v", code, err)
	}

	if !isSafeLookupCode("ROOM217") {
		t.Error("expected true for safe lookup code ROOM217")
	}
	if isSafeLookupCode("../bad") {
		t.Error("expected false for unsafe lookup code")
	}
}

func TestHubR217ConcurrentOperations(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r217TestQuiz()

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
}
