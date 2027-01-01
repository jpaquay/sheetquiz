package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r112TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r112",
		Title:   "Hub R112 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"Choice1", "Choice2"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR112CodeGenerationAndNormalization(t *testing.T) {
	if got := NormalizeRoomCode("  xyz789  "); got != "XYZ789" {
		t.Errorf("NormalizeRoomCode = %q, want 'XYZ789'", got)
	}

	code, err := generateRoomCode(RoomCodeLength)
	if err != nil {
		t.Errorf("generateRoomCode failed: %v", err)
	}
	if !IsValidRoomCode(code) {
		t.Errorf("generated room code %q is not valid", code)
	}

	if _, err := generateRoomCode(-1); err == nil {
		t.Error("expected error for negative room code length")
	}

	zeroCode, err := generateRoomCode(0)
	if err != nil || zeroCode != "" {
		t.Errorf("expected empty string for zero length, got %q, err: %v", zeroCode, err)
	}
}

func TestHubR112ConcurrentCRUDAndSweep(t *testing.T) {
	h := NewHubWithMaxRooms(5*time.Millisecond, 2*time.Millisecond, 50)
	defer h.Close()

	quiz := r112TestQuiz()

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

	time.Sleep(10 * time.Millisecond)
	_ = h.SweepExpired()
}

func TestHubR112MaxRoomsLimit(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Second, 2)
	defer h.Close()

	quiz := r112TestQuiz()

	r1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom 1 failed: %v", err)
	}
	r2, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom 2 failed: %v", err)
	}

	if r1.Code == r2.Code {
		t.Error("expected distinct room codes")
	}

	_, err = h.CreateRoom(quiz)
	if err == nil {
		t.Error("expected ErrTooManyRooms when exceeding maxRooms")
	}
}
