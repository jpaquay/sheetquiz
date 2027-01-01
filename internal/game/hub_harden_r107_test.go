package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r107TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r107",
		Title:   "Hub R107 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"ChoiceA", "ChoiceB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR107GenerateRoomCodeEdges(t *testing.T) {
	code, err := generateRoomCode(RoomCodeLength)
	if err != nil {
		t.Errorf("generateRoomCode failed: %v", err)
	}
	if !IsValidRoomCode(code) {
		t.Errorf("generated room code %q is invalid", code)
	}

	if _, err := generateRoomCode(-1); err == nil {
		t.Error("expected error for negative room code length")
	}

	zeroCode, err := generateRoomCode(0)
	if err != nil || zeroCode != "" {
		t.Errorf("expected empty string for zero length, got %q, err: %v", zeroCode, err)
	}
}

func TestHubR107ConcurrentAccessAndSweepRace(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 20)
	defer h.Close()

	quiz := r107TestQuiz()

	var wg sync.WaitGroup
	workers := 15

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			r, err := h.CreateRoom(quiz)
			if err != nil {
				return
			}
			if r != nil {
				_, _ = h.GetRoom(r.Code)
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()

	time.Sleep(20 * time.Millisecond)
	_ = h.SweepExpired()
}

func TestHubR107InvalidLookupAndNormalization(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Second, 10)
	defer h.Close()

	if got := NormalizeRoomCode("  abc1234  "); got != "ABC1234" {
		t.Errorf("NormalizeRoomCode = %q, want 'ABC1234'", got)
	}

	if _, ok := h.GetRoom(""); ok {
		t.Error("expected GetRoom to reject empty code")
	}
	if _, ok := h.GetRoom("LONGROOMCODEEXCEEDINGLIMIT1234567890"); ok {
		t.Error("expected GetRoom to reject overly long code")
	}
	if _, ok := h.GetRoom("CODE-WITH-SYMBOL!"); ok {
		t.Error("expected GetRoom to reject symbol code")
	}
}
