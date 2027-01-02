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

func r257HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r257-id",
		Title:   "Hub R257 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R257?",
				Options:      []string{"Option One", "Option Two"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
		},
	}
}

func TestHubHardenR257CodeGenErrorAfterCapEvictionStillStopsExpired(t *testing.T) {
	quiz := r257HubQuiz()
	h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 2)

	seedCodes := []string{"AB23CD", "EF45GH"}
	var idx int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		if idx < len(seedCodes) {
			c := seedCodes[idx]
			idx++
			return c, nil
		}
		return "", errors.New("entropy source failed")
	}
	h.mu.Unlock()

	rExpired, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rExpired: %v", err)
	}
	rActive, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rActive: %v", err)
	}

	now := time.Now().UTC()
	rExpired.lastActivityUnixNano.Store(now.Add(-(DefaultEmptyRoomTTL + time.Minute)).UnixNano())
	rActive.connectedClients.Store(1)
	rActive.lastActivityUnixNano.Store(now.UnixNano())

	// At capacity, CreateRoom collects and deletes rExpired, then fails in codeGen.
	// Deferred stopExpired must still stop rExpired and release stopWG so Close does not hang.
	if _, err := h.CreateRoom(quiz); err == nil || !strings.Contains(err.Error(), "entropy source failed") {
		t.Fatalf("expected codeGen error, got %v", err)
	}
	if _, ok := h.GetRoom(rExpired.Code); ok {
		t.Fatalf("expected expired room %s removed even when codeGen failed", rExpired.Code)
	}
	select {
	case <-rExpired.Done():
	default:
		t.Fatalf("expected expired room %s Done() closed even when codeGen failed", rExpired.Code)
	}

	// Collide twice, then emit an ambiguous character ('0', 'O', '1', 'I', 'L'); must fail immediately on attempt 3.
	attemptSeq := []string{"EF45GH", "ef45gh", "AB01CD"}
	var calls int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		c := attemptSeq[calls]
		calls++
		return c, nil
	}
	h.mu.Unlock()

	if _, err := h.CreateRoom(quiz); err == nil || !strings.Contains(err.Error(), "invalid generated room code") {
		t.Fatalf("expected invalid generated room code error, got %v", err)
	}
	if calls != 3 {
		t.Fatalf("codeGen calls = %d, want 3 (no retry after invalid code)", calls)
	}

	// Verify Close finishes cleanly and promptly without stopWG deadlock.
	done := make(chan struct{})
	go func() {
		h.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Hub.Close timed out (possible stopWG leak)")
	}
}

func TestHubHardenR257NilCodeGenFallbackExactRetriesAndFutureActivity(t *testing.T) {
	quiz := r257HubQuiz()
	if code, err := generateRoomCode(0); err != nil || code != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", code, err)
	}
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("generateRoomCode(-1) expected error")
	}

	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 4)
	defer h.Close()

	// nil codeGen falls back to generateRoomCode.
	h.mu.Lock()
	h.codeGen = nil
	h.mu.Unlock()
	rFirst, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom with nil codeGen: %v", err)
	}
	if !IsValidRoomCode(rFirst.Code) {
		t.Fatalf("fallback generated invalid room code %q", rFirst.Code)
	}

	// Collide exactly MaxRoomCodeRetries-1 times, then succeed on the final attempt.
	var collideCalls int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		collideCalls++
		if collideCalls < MaxRoomCodeRetries {
			return rFirst.Code, nil
		}
		return "JK23MN", nil
	}
	h.mu.Unlock()
	rSecond, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("expected success on final retry attempt: %v", err)
	}
	if rSecond.Code != "JK23MN" || collideCalls != MaxRoomCodeRetries {
		t.Fatalf("rSecond.Code=%q collideCalls=%d, want JK23MN and %d", rSecond.Code, collideCalls, MaxRoomCodeRetries)
	}

	// Collide all MaxRoomCodeRetries times -> ErrRoomCodeExhausted.
	var exhaustCalls int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		exhaustCalls++
		return rFirst.Code, nil
	}
	h.mu.Unlock()
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Fatalf("expected ErrRoomCodeExhausted, got %v", err)
	}
	if exhaustCalls != MaxRoomCodeRetries {
		t.Fatalf("exhaustCalls = %d, want %d", exhaustCalls, MaxRoomCodeRetries)
	}

	// Future LastActivity (negative idle) must never be swept.
	now := time.Now().UTC()
	rFirst.lastActivityUnixNano.Store(now.Add(10 * time.Minute).UnixNano())
	rSecond.lastActivityUnixNano.Store(now.Add(-4 * time.Minute).UnixNano())
	if swept := h.SweepExpired(); swept != 0 {
		t.Fatalf("SweepExpired swept %d rooms with future/fresh activity, want 0", swept)
	}

	// Exact maxLookupRoomCodeLen (32) passes safe lookup check; 33 fails even after trim rules.
	code32 := strings.Repeat("A", maxLookupRoomCodeLen)
	if !isSafeLookupCode(NormalizeRoomCode("  " + strings.ToLower(code32) + "  ")) {
		t.Fatal("normalized 32-char code should pass isSafeLookupCode")
	}
	if got, ok := h.GetRoom("  " + strings.ToLower(code32) + "  "); ok || got != nil {
		t.Fatalf("absent 32-char code should return (nil, false), got (%v, %v)", got, ok)
	}
	code33 := code32 + "A"
	if isSafeLookupCode(NormalizeRoomCode(code33)) {
		t.Fatal("33-char code must fail isSafeLookupCode")
	}
	if _, ok := h.GetRoom(code33); ok {
		t.Fatal("33-char code must return false from GetRoom")
	}
}

func TestHubHardenR257ConcurrentEvictErrorAndLookupRace(t *testing.T) {
	quiz := r257HubQuiz()
	h := NewHubWithMaxRooms(15*time.Millisecond, 5*time.Millisecond, 5)

	var seq atomic.Uint64
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		n := seq.Add(1)
		switch n % 5 {
		case 0:
			return "", errors.New("transient gen error")
		case 1:
			return "0OIL12", nil // excluded ambiguous chars
		case 2:
			return "  ab23cd ", nil
		default:
			return generateRoomCode(RoomCodeLength)
		}
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				r, err := h.CreateRoom(quiz)
				if err == nil && (id+i)%2 == 0 {
					r.lastActivityUnixNano.Store(time.Now().UTC().Add(-time.Minute).UnixNano())
				}
				if i%4 == 0 {
					_ = h.SweepExpired()
				}
				_, _ = h.GetRoom(strings.Repeat("a", maxLookupRoomCodeLen))
				_, _ = h.GetRoom(strings.Repeat("a", maxLookupRoomCodeLen+1))
				_, _ = h.GetRoom("0oil12")
			}
		}(g)
	}

	time.Sleep(10 * time.Millisecond)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Close()
		}()
	}
	wg.Wait()

	if got := h.SweepExpired(); got != 0 {
		t.Fatalf("SweepExpired after Close = %d, want 0", got)
	}
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom after Close = %v, want ErrRoomClosed", err)
	}
}
