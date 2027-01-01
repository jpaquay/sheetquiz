package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r221TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r221-id",
		Title:   "Hub R221 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R221?",
				Options:      []string{"Choice1", "Choice2"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR221Edges(t *testing.T) {
	// 1. Room code validation and normalization edges
	if !IsValidRoomCode("ABC234") {
		t.Error("expected valid room code ABC234")
	}
	if IsValidRoomCode("INVALID_CODE!") {
		t.Error("expected invalid room code for special chars")
	}

	norm := NormalizeRoomCode("  abc234  ")
	if norm != "ABC234" {
		t.Errorf("NormalizeRoomCode = %q, want ABC234", norm)
	}

	if !isSafeLookupCode("ABC234") {
		t.Error("expected safe lookup code ABC234")
	}

	// 2. Hub with max rooms capacity
	h := NewHubWithMaxRooms(time.Minute, time.Second, 10)
	defer h.Close()

	if h.maxRooms != 10 {
		t.Errorf("maxRooms = %d, want 10", h.maxRooms)
	}

	quiz := r221TestQuiz()
	room, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	if room == nil {
		t.Fatal("expected non-nil room")
	}

	fetched, ok := h.GetRoom(room.Code)
	if !ok || fetched == nil {
		t.Errorf("GetRoom(%s) failed", room.Code)
	}

	// 3. Sweep expired and close
	swept := h.SweepExpired()
	if swept < 0 {
		t.Errorf("SweepExpired returned negative: %d", swept)
	}
}

func TestHubR221ConcurrentRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r221TestQuiz()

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
				_ = NormalizeRoomCode(room.Code)
				_ = IsValidRoomCode(room.Code)
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()
}
