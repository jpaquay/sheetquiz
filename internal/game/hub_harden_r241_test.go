package game

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r241HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r241-id",
		Title:   "Hub R241 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R241?",
				Options:      []string{"OptionA", "OptionB"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
		},
	}
}

func TestHubR241DefaultsCodeGenAndLookupEdges(t *testing.T) {
	// generateRoomCode rejects negative length and allows zero length.
	if _, err := generateRoomCode(-1); err == nil {
		t.Error("expected error for negative length")
	}
	if empty, err := generateRoomCode(0); err != nil || empty != "" {
		t.Errorf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", empty, err)
	}
	sample, err := generateRoomCode(RoomCodeLength)
	if err != nil || !IsValidRoomCode(sample) {
		t.Errorf("generateRoomCode(%d) = (%q, %v)", RoomCodeLength, sample, err)
	}

	// Non-positive arguments apply documented defaults.
	defHub := NewHubWithMaxRooms(0, 0, 0)
	defer defHub.Close()
	if defHub.ttl != 30*time.Minute || defHub.maxRooms != DefaultMaxRooms || defHub.emptyTTL != DefaultEmptyRoomTTL {
		t.Errorf("unexpected defaults: ttl=%v emptyTTL=%v maxRooms=%d", defHub.ttl, defHub.emptyTTL, defHub.maxRooms)
	}

	// ttl smaller than DefaultEmptyRoomTTL caps emptyTTL at ttl.
	shortHub := NewHubWithMaxRooms(2*time.Minute, 50*time.Millisecond, 2)
	defer shortHub.Close()
	if shortHub.emptyTTL != 2*time.Minute {
		t.Errorf("emptyTTL = %v, want 2m", shortHub.emptyTTL)
	}

	quiz := r241HubQuiz()
	if _, err := shortHub.CreateRoom(nil); err == nil {
		t.Error("expected error for nil quiz")
	}

	// codeGen == nil falls back to generateRoomCode.
	shortHub.mu.Lock()
	shortHub.codeGen = nil
	shortHub.mu.Unlock()
	r0, err := shortHub.CreateRoom(quiz)
	if err != nil || !IsValidRoomCode(r0.Code) {
		t.Fatalf("CreateRoom with nil codeGen failed: room=%v err=%v", r0, err)
	}

	// codeGen returning padded lowercase valid code is normalized.
	shortHub.mu.Lock()
	shortHub.codeGen = func(int) (string, error) { return "  ab23cd  ", nil }
	shortHub.mu.Unlock()
	r1, err := shortHub.CreateRoom(quiz)
	if err != nil || r1.Code != "AB23CD" {
		t.Fatalf("expected normalized code AB23CD: room=%v err=%v", r1, err)
	}

	// GetRoom lookup edges: empty, whitespace, >32 chars, internal space, punctuation, ambiguous chars.
	badLookups := []string{
		"",
		"   ",
		strings.Repeat("A", maxLookupRoomCodeLen+1),
		"AB 23CD",
		"AB-23C",
	}
	for _, code := range badLookups {
		if _, ok := shortHub.GetRoom(code); ok {
			t.Errorf("GetRoom(%q) unexpectedly found room", code)
		}
	}
	// Ambiguous chars are safe for lookup (just won't match generated rooms).
	if !isSafeLookupCode(strings.Repeat("0", maxLookupRoomCodeLen)) {
		t.Error("expected 32-char alphanumeric lookup code to be safe")
	}
	if _, ok := shortHub.GetRoom("01ILOO"); ok {
		t.Error("did not expect ambiguous lookup code to match any room")
	}
	if got, ok := shortHub.GetRoom("  ab23cd\t"); !ok || got != r1 {
		t.Errorf("GetRoom normalized lookup failed: ok=%v got=%v", ok, got)
	}
}

func TestHubR241CodeGenFailuresRetryAndEvictOnCap(t *testing.T) {
	quiz := r241HubQuiz()
	h := NewHubWithMaxRooms(20*time.Millisecond, time.Hour, 1)

	// codeGen returning error propagates error and leaves hub empty.
	sentinel := errors.New("entropy unavailable")
	h.mu.Lock()
	h.codeGen = func(int) (string, error) { return "", sentinel }
	h.mu.Unlock()
	if _, err := h.CreateRoom(quiz); !errors.Is(err, sentinel) {
		t.Errorf("expected sentinel error, got %v", err)
	}

	// codeGen returning invalid ambiguous characters fails cleanly.
	h.mu.Lock()
	h.codeGen = func(int) (string, error) { return "AB01CD", nil }
	h.mu.Unlock()
	if _, err := h.CreateRoom(quiz); err == nil || !strings.Contains(err.Error(), "invalid generated room code") {
		t.Errorf("expected invalid generated room code error, got %v", err)
	}

	// Seed single room to hit maxRooms = 1.
	h.mu.Lock()
	h.codeGen = func(int) (string, error) { return "KMNQ23", nil }
	h.mu.Unlock()
	first, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom first failed: %v", err)
	}

	// Active room at cap returns ErrTooManyRooms.
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) {
		t.Errorf("expected ErrTooManyRooms while first is active, got %v", err)
	}

	// Wait for first room to expire; CreateRoom must evict it and retry past MaxRoomCodeRetries-1 collisions.
	time.Sleep(35 * time.Millisecond)

	// Exhaust retries against a freshly-created room.
	h2 := NewHubWithMaxRooms(time.Minute, time.Hour, 2)
	defer h2.Close()
	h2.mu.Lock()
	h2.codeGen = func(int) (string, error) { return "PQRS45", nil }
	h2.mu.Unlock()
	if _, err := h2.CreateRoom(quiz); err != nil {
		t.Fatalf("h2 CreateRoom failed: %v", err)
	}
	if _, err := h2.CreateRoom(quiz); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Errorf("expected ErrRoomCodeExhausted, got %v", err)
	}

	// Collide MaxRoomCodeRetries-1 times, then succeed on the final attempt.
	var calls int
	h2.mu.Lock()
	h2.codeGen = func(int) (string, error) {
		calls++
		if calls < MaxRoomCodeRetries {
			return "PQRS45", nil
		}
		return "TUVW67", nil
	}
	h2.mu.Unlock()
	rLast, err := h2.CreateRoom(quiz)
	if err != nil || rLast.Code != "TUVW67" || calls != MaxRoomCodeRetries {
		t.Errorf("expected success on final retry: room=%v err=%v calls=%d", rLast, err, calls)
	}

	// Evict expired room on cap in h.
	h.mu.Lock()
	h.codeGen = func(int) (string, error) { return "WXYZ89", nil }
	h.mu.Unlock()
	replacement, err := h.CreateRoom(quiz)
	if err != nil || replacement.Code != "WXYZ89" {
		t.Fatalf("expected expired room evicted on cap: room=%v err=%v", replacement, err)
	}
	if _, ok := h.GetRoom(first.Code); ok {
		t.Errorf("expected expired room %s evicted", first.Code)
	}

	// Close stops hub and subsequent CreateRoom returns ErrRoomClosed.
	h.Close()
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Errorf("expected ErrRoomClosed after Close, got %v", err)
	}
}

func TestHubR241ConcurrentCloseSweepAndCreateRace(t *testing.T) {
	quiz := r241HubQuiz()
	h := NewHubWithMaxRooms(10*time.Millisecond, 5*time.Millisecond, 8)

	var closed atomic.Bool
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if r, err := h.CreateRoom(quiz); err == nil {
					_, _ = h.GetRoom(r.Code)
				} else if closed.Load() && !errors.Is(err, ErrRoomClosed) && !errors.Is(err, ErrTooManyRooms) {
					t.Errorf("unexpected error after close: %v", err)
				}
				_ = h.SweepExpired()
				_, _ = h.GetRoom("BAD#CODE")
				_, _ = h.GetRoom(strings.Repeat("Z", 40))
			}
		}(i)
	}

	// Invoke multiple concurrent Close() calls while workers create/sweep/get.
	var closeWG sync.WaitGroup
	for i := 0; i < 4; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			closed.Store(true)
			h.Close()
		}()
	}
	closeWG.Wait()
	wg.Wait()

	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Errorf("expected ErrRoomClosed after concurrent Close, got %v", err)
	}
}
