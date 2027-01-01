package game

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r83TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r83",
		Title:   "Hub R83 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"OptionA", "OptionB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestHubR83ConstructorAndBoundsEdges(t *testing.T) {
	// Test NewHub default parameters and NewHubWithMaxRooms edge handling.
	h1 := NewHub(0, 0)
	defer h1.Close()
	if h1.maxRooms != DefaultMaxRooms || h1.ttl <= 0 {
		t.Fatalf("NewHub defaults invalid: maxRooms=%d ttl=%v", h1.maxRooms, h1.ttl)
	}

	h2 := NewHubWithMaxRooms(-time.Minute, -time.Second, 0)
	defer h2.Close()
	if h2.maxRooms != DefaultMaxRooms || h2.ttl <= 0 {
		t.Fatalf("NewHubWithMaxRooms invalid inputs handling failed: maxRooms=%d ttl=%v", h2.maxRooms, h2.ttl)
	}
}

func TestHubR83CreateRoomClosedAndCapacity(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 1)
	defer h.Close()

	quiz := r83TestQuiz()
	r1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer r1.Stop()

	// Attempt second room when maxRooms=1 should trigger expiration or ErrTooManyRooms.
	_, err = h.CreateRoom(quiz)
	if !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom at capacity error = %v, want ErrTooManyRooms", err)
	}

	// Test CreateRoom when Hub is already closed.
	closedHub := NewHubWithMaxRooms(time.Minute, time.Hour, 10)
	closedHub.Close()
	_, err = closedHub.CreateRoom(quiz)
	if !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom on closed hub error = %v, want ErrRoomClosed", err)
	}
}

func TestHubR83GetRoomAndLookupEdges(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 10)
	defer h.Close()

	quiz := r83TestQuiz()
	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer r.Stop()

	code := r.Code

	// Case-insensitive lookup.
	found, ok := h.GetRoom(strings.ToLower(code))
	if !ok || found != r {
		t.Fatalf("GetRoom case-insensitive lookup failed: ok=%v", ok)
	}

	// Unsafe lookup codes (length > 32 or invalid characters).
	if _, ok := h.GetRoom(""); ok {
		t.Fatal("empty lookup code should fail")
	}
	if _, ok := h.GetRoom(strings.Repeat("A", 33)); ok {
		t.Fatal("oversized lookup code should fail")
	}
	if _, ok := h.GetRoom("AB-123"); ok {
		t.Fatal("lookup code with hyphen should fail")
	}
	if _, ok := h.GetRoom("ab1234"); ok {
		t.Fatal("lookup code with lowercase should fail")
	}
}

func TestHubR83SweepAndExpiration(t *testing.T) {
	h := NewHubWithMaxRooms(10*time.Millisecond, time.Hour, 10)
	defer h.Close()

	quiz := r83TestQuiz()
	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer r.Stop()

	// Wait for TTL expiration.
	time.Sleep(25 * time.Millisecond)

	swept := h.SweepExpired()
	if swept != 1 {
		t.Fatalf("SweepExpired() = %d, want 1", swept)
	}

	// Subsequent sweep should find 0 expired.
	if sweptAgain := h.SweepExpired(); sweptAgain != 0 {
		t.Fatalf("SweepExpired() second time = %d, want 0", sweptAgain)
	}
}

func TestHubR83ConcurrentStress(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 100)
	defer h.Close()

	quiz := r83TestQuiz()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				r, err := h.CreateRoom(quiz)
				if err == nil && r != nil {
					_ = r.Code
					_, _ = h.GetRoom(r.Code)
				}
				_ = h.SweepExpired()
			}
		}(i)
	}
	wg.Wait()
}
