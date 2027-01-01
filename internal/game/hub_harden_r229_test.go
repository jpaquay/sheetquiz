package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r229TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r229-id",
		Title:   "Hub R229 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R229?",
				Options:      []string{"Choice1", "Choice2"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR229Edges(t *testing.T) {
	// 1. Room code validation and normalization edges
	if !IsValidRoomCode("R229AB") {
		t.Error("expected valid room code R229AB")
	}
	if IsValidRoomCode("BAD@CODE!") {
		t.Error("expected invalid room code with special chars")
	}

	norm := NormalizeRoomCode("  r229ab  ")
	if norm != "R229AB" {
		t.Errorf("NormalizeRoomCode = %q, want R229AB", norm)
	}

	if !isSafeLookupCode("R229AB") {
		t.Error("expected safe lookup code R229AB")
	}

	// 2. Hub capacity and TTL setup
	h := NewHubWithMaxRooms(time.Minute, time.Second, 20)
	defer h.Close()

	if h.maxRooms != 20 {
		t.Errorf("maxRooms = %d, want 20", h.maxRooms)
	}

	quiz := r229TestQuiz()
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

	swept := h.SweepExpired()
	if swept < 0 {
		t.Errorf("SweepExpired returned negative: %d", swept)
	}
}

func TestHubR229ConcurrentRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r229TestQuiz()

	var wg sync.WaitGroup
	workers := 40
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
