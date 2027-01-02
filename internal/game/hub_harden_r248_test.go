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

func r248HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r248-id",
		Title:   "Hub R248 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R248?",
				Options:      []string{"ChoiceOne", "ChoiceTwo"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubHardenR248ConstructorsAlphabetAndLookupEdges(t *testing.T) {
	// Negative constructor parameters fall back to documented defaults.
	negHub := NewHubWithMaxRooms(-5*time.Minute, -time.Second, -10)
	defer negHub.Close()
	if negHub.ttl != 30*time.Minute || negHub.emptyTTL != DefaultEmptyRoomTTL || negHub.maxRooms != DefaultMaxRooms {
		t.Errorf("negative args produced ttl=%v emptyTTL=%v maxRooms=%d", negHub.ttl, negHub.emptyTTL, negHub.maxRooms)
	}

	// NewHub wrapper applies DefaultMaxRooms and caps emptyTTL at DefaultEmptyRoomTTL.
	bigHub := NewHub(10*time.Minute, time.Hour)
	defer bigHub.Close()
	if bigHub.maxRooms != DefaultMaxRooms || bigHub.ttl != 10*time.Minute || bigHub.emptyTTL != DefaultEmptyRoomTTL {
		t.Errorf("NewHub(10m, 1h) produced ttl=%v emptyTTL=%v maxRooms=%d", bigHub.ttl, bigHub.emptyTTL, bigHub.maxRooms)
	}

	// Boundary ttl == DefaultEmptyRoomTTL keeps emptyTTL equal to DefaultEmptyRoomTTL.
	eqHub := NewHub(DefaultEmptyRoomTTL, time.Hour)
	defer eqHub.Close()
	if eqHub.emptyTTL != DefaultEmptyRoomTTL {
		t.Errorf("emptyTTL = %v, want %v", eqHub.emptyTTL, DefaultEmptyRoomTTL)
	}

	// Every character in roomCodeAlphabet is valid; excluded lookalikes and non-ASCII runes are rejected.
	for i := 0; i < len(roomCodeAlphabet); i++ {
		code := strings.Repeat(roomCodeAlphabet[i:i+1], RoomCodeLength)
		if !IsValidRoomCode(code) {
			t.Errorf("IsValidRoomCode(%q) = false, want true", code)
		}
	}
	for _, invalid := range []string{
		"",
		"ABCDE",
		"ABCDEFG",
		"0AAAAA",
		"1AAAAA",
		"IAAAAA",
		"LAAAAA",
		"OAAAAA",
		"aaaaaa",
		"AB CDE",
		"ΑBCDEF", // Greek capital Alpha lookalike
		"ＡBCDEF", // fullwidth Latin A
	} {
		if IsValidRoomCode(invalid) {
			t.Errorf("IsValidRoomCode(%q) = true, want false", invalid)
		}
	}

	// NormalizeRoomCode trims mixed ASCII whitespace and uppercases.
	if got := NormalizeRoomCode("\r\n\t ab23cd \t\n"); got != "AB23CD" {
		t.Errorf("NormalizeRoomCode = %q, want AB23CD", got)
	}

	// isSafeLookupCode checks length (1..32) and strict uppercase ASCII alphanumeric.
	if !isSafeLookupCode("A") || !isSafeLookupCode(strings.Repeat("9", maxLookupRoomCodeLen)) {
		t.Errorf("expected length 1 and %d uppercase alphanumeric codes to be safe", maxLookupRoomCodeLen)
	}
	for _, unsafe := range []string{
		"",
		"abc123", // lowercase rejected prior to NormalizeRoomCode
		"AB-23C",
		"AB_23C",
		"AB\x00CD",
		"ΑBCDEF", // Greek capital Alpha
		strings.Repeat("A", maxLookupRoomCodeLen+1),
	} {
		if isSafeLookupCode(unsafe) {
			t.Errorf("isSafeLookupCode(%q) = true, want false", unsafe)
		}
	}
}

func TestHubHardenR248EmptyTTLVsActiveTTLAndEvictThenFail(t *testing.T) {
	quiz := r248HubQuiz()
	h := NewHubWithMaxRooms(30*time.Minute, time.Hour, 2)

	h.mu.Lock()
	h.codeGen = func() func(int) (string, error) {
		codes := []string{"AB23CD", "EF45GH"}
		i := 0
		return func(int) (string, error) {
			c := codes[i]
			i++
			return c, nil
		}
	}()
	h.mu.Unlock()

	rEmpty, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom empty failed: %v", err)
	}
	rActive, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom active failed: %v", err)
	}

	// Age both rooms past emptyTTL (5m) but well below ttl (30m).
	agedEmpty := time.Now().UTC().Add(-(DefaultEmptyRoomTTL + time.Minute)).UnixNano()
	rEmpty.lastActivityUnixNano.Store(agedEmpty)
	rActive.lastActivityUnixNano.Store(agedEmpty)
	rActive.connectedClients.Store(1)

	// SweepExpired must evict the empty room while preserving the connected room.
	if evicted := h.SweepExpired(); evicted != 1 {
		t.Fatalf("SweepExpired = %d, want 1", evicted)
	}
	if _, ok := h.GetRoom(rEmpty.Code); ok {
		t.Errorf("expected empty room %s evicted past emptyTTL", rEmpty.Code)
	}
	if _, ok := h.GetRoom(rActive.Code); !ok {
		t.Errorf("expected active room %s retained below ttl", rActive.Code)
	}

	// Age the connected room past full ttl; SweepExpired must now evict it even with connected clients.
	agedFull := time.Now().UTC().Add(-31 * time.Minute).UnixNano()
	rActive.lastActivityUnixNano.Store(agedFull)
	if evicted := h.SweepExpired(); evicted != 1 {
		t.Fatalf("SweepExpired past full ttl = %d, want 1", evicted)
	}
	rActive.connectedClients.Store(0)
	if _, ok := h.GetRoom(rActive.Code); ok {
		t.Errorf("expected room %s evicted past full ttl", rActive.Code)
	}

	// Test evict-on-cap followed by codeGen error still stops expired room and keeps stopWG balanced.
	hCap := NewHubWithMaxRooms(10*time.Minute, time.Hour, 1)
	hCap.mu.Lock()
	hCap.codeGen = func(int) (string, error) { return "JK67MN", nil }
	hCap.mu.Unlock()
	rOld, err := hCap.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rOld failed: %v", err)
	}
	rOld.lastActivityUnixNano.Store(time.Now().UTC().Add(-15 * time.Minute).UnixNano())

	sentinel := errors.New("rng failure after evict")
	hCap.mu.Lock()
	hCap.codeGen = func(int) (string, error) { return "", sentinel }
	hCap.mu.Unlock()
	if _, err := hCap.CreateRoom(quiz); !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
	if _, ok := hCap.GetRoom(rOld.Code); ok {
		t.Errorf("expected expired room %s removed despite codeGen error", rOld.Code)
	}

	// CreateRoom reusing a code evicted in the very same call succeeds cleanly.
	hCap.mu.Lock()
	hCap.codeGen = func(int) (string, error) { return "PQ89RS", nil }
	hCap.mu.Unlock()
	rReuse1, err := hCap.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rReuse1 failed: %v", err)
	}
	rReuse1.lastActivityUnixNano.Store(time.Now().UTC().Add(-15 * time.Minute).UnixNano())
	rReuse2, err := hCap.CreateRoom(quiz)
	if err != nil || rReuse2 == rReuse1 || rReuse2.Code != "PQ89RS" {
		t.Fatalf("expected replacement room with reused code PQ89RS: room=%v err=%v", rReuse2, err)
	}

	// Invalid generated code variants fail cleanly.
	for _, bad := range []string{"", "ABCDE", "ABCDEFG", "AB CDE", "  ab0cde  ", "AB\x00CDE"} {
		hBad := NewHubWithMaxRooms(time.Minute, time.Hour, 1)
		hBad.mu.Lock()
		hBad.codeGen = func(int) (string, error) { return bad, nil }
		hBad.mu.Unlock()
		if _, err := hBad.CreateRoom(quiz); err == nil || !strings.Contains(err.Error(), "invalid generated room code") {
			t.Errorf("codeGen=%q: err=%v, want invalid generated room code", bad, err)
		}
		hBad.Close()
	}

	// Sequential double Close is safe and idempotent.
	hCap.Close()
	hCap.Close()
	h.Close()
}

func TestHubHardenR248GCLoopAutoEvictsAndEmptyClose(t *testing.T) {
	// Closing an empty hub returns promptly.
	emptyHub := NewHub(time.Minute, time.Minute)
	emptyHub.Close()

	// Background gcLoop evicts expired rooms automatically without manual SweepExpired.
	h := NewHubWithMaxRooms(15*time.Millisecond, 5*time.Millisecond, 4)
	defer h.Close()

	r, err := h.CreateRoom(r248HubQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	r.lastActivityUnixNano.Store(time.Now().UTC().Add(-time.Second).UnixNano())

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, ok := h.GetRoom(r.Code); !ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected gcLoop to evict expired room %s", r.Code)
}

func TestHubHardenR248ConcurrentEmptyTTLEvictSweepAndLookupRace(t *testing.T) {
	quiz := r248HubQuiz()
	h := NewHubWithMaxRooms(25*time.Millisecond, 4*time.Millisecond, 12)

	var created atomic.Int64
	var evicted atomic.Int64
	var wg sync.WaitGroup

	// Writers create rooms and occasionally backdate lastActivityUnixNano to stress emptyTTL sweeps.
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if r, err := h.CreateRoom(quiz); err == nil {
					created.Add(1)
					if (id+i)%2 == 0 {
						r.lastActivityUnixNano.Store(time.Now().UTC().Add(-time.Minute).UnixNano())
					}
					_, _ = h.GetRoom(strings.ToLower(r.Code))
					_, _ = h.GetRoom(" " + r.Code + " ")
				} else if !errors.Is(err, ErrTooManyRooms) && !errors.Is(err, ErrRoomClosed) {
					t.Errorf("unexpected CreateRoom error: %v", err)
				}
			}
		}(g)
	}

	// Sweepers and invalid-code readers run concurrently.
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				evicted.Add(int64(h.SweepExpired()))
				_, _ = h.GetRoom("ΑBCDEF")
				_, _ = h.GetRoom("ab-23c")
				_, _ = h.GetRoom("")
				_, _ = h.GetRoom(strings.Repeat("Q", maxLookupRoomCodeLen+1))
			}
		}()
	}

	wg.Wait()
	h.Close()

	if created.Load() == 0 {
		t.Fatal("expected at least one room created")
	}
	if _, ok := h.GetRoom("AB23CD"); ok {
		t.Fatal("expected hub empty after Close")
	}
	if evicted.Load() < 0 {
		t.Fatal("evicted count must be non-negative")
	}
}
