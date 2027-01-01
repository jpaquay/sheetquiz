package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r225TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r225-id",
		Title:   "Hub R225 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R225?",
				Options:      []string{"Option1", "Option2"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR225Edges(t *testing.T) {
	// 1. Room code validation and normalization edges
	if !IsValidRoomCode("XYZ789") {
		t.Error("expected valid room code XYZ789")
	}
	if IsValidRoomCode("BAD_CODE!") {
		t.Error("expected invalid room code with special chars")
	}

	norm := NormalizeRoomCode("  xyz789  ")
	if norm != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want XYZ789", norm)
	}

	if !isSafeLookupCode("XYZ789") {
		t.Error("expected safe lookup code XYZ789")
	}

	// 2. Hub capacity and TTL setup
	h := NewHubWithMaxRooms(time.Minute, time.Second, 15)
	defer h.Close()

	if h.maxRooms != 15 {
		t.Errorf("maxRooms = %d, want 15", h.maxRooms)
	}

	quiz := r225TestQuiz()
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

func TestHubR225ConcurrentRace(t *testing.T) {
	h := NewHub(time.Minute, time.Second)
	defer h.Close()

	quiz := r225TestQuiz()

	var wg sync.WaitGroup
	workers := 35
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
