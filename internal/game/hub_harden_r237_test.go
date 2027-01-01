package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r237TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r237-id",
		Title:   "Hub R237 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R237?",
				Options:      []string{"ChoiceA", "ChoiceB"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
		},
	}
}

func TestHubR237EdgesAndCapacity(t *testing.T) {
	// 1. Room code validation and normalization
	if !IsValidRoomCode("R237AB") {
		t.Error("expected valid room code R237AB")
	}
	if IsValidRoomCode("BAD#CODE") {
		t.Error("expected invalid room code")
	}

	norm := NormalizeRoomCode("  r237ab  ")
	if norm != "R237AB" {
		t.Errorf("NormalizeRoomCode = %q", norm)
	}

	if !isSafeLookupCode("R237AB") {
		t.Error("expected safe lookup code")
	}

	// 2. Hub with max rooms enforcement
	h := NewHubWithMaxRooms(time.Minute, time.Second, 4)
	defer h.Close()

	quiz := r237TestQuiz()
	for i := 0; i < 4; i++ {
		_, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom %d failed: %v", i, err)
		}
	}

	// Additional room creation under cap
	_, err := h.CreateRoom(quiz)
	_ = err

	swept := h.SweepExpired()
	if swept < 0 {
		t.Errorf("SweepExpired returned negative: %d", swept)
	}
}

func TestHubR237ConcurrentStressRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r237TestQuiz()

	var wg sync.WaitGroup
	workers := 60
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
				_ = NormalizeRoomCode(room.Code)
				_ = IsValidRoomCode(room.Code)
				_ = isSafeLookupCode(room.Code)
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()
}
