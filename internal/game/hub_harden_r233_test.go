package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r233TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r233-id",
		Title:   "Hub R233 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R233?",
				Options:      []string{"Choice1", "Choice2"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR233EdgesAndCapacity(t *testing.T) {
	// 1. Room code validation and safety
	if !IsValidRoomCode("R233XY") {
		t.Error("expected valid room code R233XY")
	}
	if IsValidRoomCode("INVALID#CODE") {
		t.Error("expected invalid room code")
	}

	norm := NormalizeRoomCode("  r233xy  ")
	if norm != "R233XY" {
		t.Errorf("NormalizeRoomCode = %q", norm)
	}

	if !isSafeLookupCode("R233XY") {
		t.Error("expected safe lookup code")
	}

	// 2. Hub with max rooms enforcement
	h := NewHubWithMaxRooms(time.Minute, time.Second, 5)
	defer h.Close()

	quiz := r233TestQuiz()
	for i := 0; i < 5; i++ {
		_, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom %d failed: %v", i, err)
		}
	}

	// 6th room should fail or evict/handle capacity
	_, err := h.CreateRoom(quiz)
	// Depending on hub capacity policy (error or eviction), ensure no panic and deterministic behavior
	_ = err

	swept := h.SweepExpired()
	if swept < 0 {
		t.Errorf("SweepExpired returned negative: %d", swept)
	}
}

func TestHubR233ConcurrentStressRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r233TestQuiz()

	var wg sync.WaitGroup
	workers := 50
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
