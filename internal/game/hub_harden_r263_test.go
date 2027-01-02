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

func r263HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r263-id",
		Title:   "Hub R263 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R263?",
				Options:      []string{"Alpha", "Beta"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubHardenR263DefaultBoundsAndConnectedEmptyTTL(t *testing.T) {
	// Non-positive ttl, gcInterval, and maxRooms normalize to safe positive defaults.
	hDef := NewHubWithMaxRooms(0, -10*time.Millisecond, 0)
	defer hDef.Close()
	if hDef.ttl != 30*time.Minute {
		t.Fatalf("default ttl = %v, want 30m", hDef.ttl)
	}
	if hDef.emptyTTL != DefaultEmptyRoomTTL {
		t.Fatalf("default emptyTTL = %v, want %v", hDef.emptyTTL, DefaultEmptyRoomTTL)
	}
	if hDef.maxRooms != DefaultMaxRooms {
		t.Fatalf("default maxRooms = %d, want %d", hDef.maxRooms, DefaultMaxRooms)
	}

	// When ttl < DefaultEmptyRoomTTL, emptyTTL is clamped down to ttl.
	hShort := NewHubWithMaxRooms(2*time.Minute, time.Hour, 1)
	defer hShort.Close()
	if hShort.emptyTTL != 2*time.Minute {
		t.Fatalf("clamped emptyTTL = %v, want 2m", hShort.emptyTTL)
	}

	quiz := r263HubQuiz()
	if _, err := hShort.CreateRoom(nil); err == nil {
		t.Fatal("CreateRoom(nil) must return error")
	}

	// At capacity with a connected room whose idle > emptyTTL but <= ttl:
	// room must NOT be evicted and CreateRoom must fail with ErrTooManyRooms.
	hCap := NewHubWithMaxRooms(10*time.Minute, time.Hour, 1)
	defer hCap.Close()
	r, err := hCap.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	r.connectedClients.Store(1)
	r.lastActivityUnixNano.Store(time.Now().UTC().Add(-(DefaultEmptyRoomTTL + time.Minute)).UnixNano())

	if swept := hCap.SweepExpired(); swept != 0 {
		t.Fatalf("connected room idle below ttl was swept (%d)", swept)
	}
	if _, err := hCap.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom with full connected room = %v, want ErrTooManyRooms", err)
	}

	// Once idle exceeds ttl, even a connected room is evicted and capacity reopens.
	r.lastActivityUnixNano.Store(time.Now().UTC().Add(-11 * time.Minute).UnixNano())
	rNew, err := hCap.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom after ttl expiry eviction: %v", err)
	}
	select {
	case <-r.Done():
	default:
		t.Fatalf("evicted room %s Done() was not closed", r.Code)
	}
	if _, ok := hCap.GetRoom(rNew.Code); !ok {
		t.Fatalf("new room %s missing after replacement", rNew.Code)
	}
}

func TestHubHardenR263CodeNormalizationAndLookupSanitization(t *testing.T) {
	quiz := r263HubQuiz()
	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 4)
	defer h.Close()

	// Wrong-length generated codes fail immediately without retry.
	for _, bad := range []string{"", "AB23C", "AB23CDE"} {
		var calls int
		h.mu.Lock()
		h.codeGen = func(int) (string, error) {
			calls++
			return bad, nil
		}
		h.mu.Unlock()
		if _, err := h.CreateRoom(quiz); err == nil || !strings.Contains(err.Error(), "invalid generated room code") {
			t.Fatalf("bad code %q: got err=%v, want invalid generated room code", bad, err)
		}
		if calls != 1 {
			t.Fatalf("bad code %q retried (%d calls), want 1", bad, calls)
		}
	}

	// Surrounding whitespace and lowercase from codeGen normalize cleanly.
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		return " \tab23cd\n ", nil
	}
	h.mu.Unlock()
	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom normalized: %v", err)
	}
	if r.Code != "AB23CD" {
		t.Fatalf("r.Code = %q, want AB23CD", r.Code)
	}
	if got, ok := h.GetRoom("  ab23cd\t"); !ok || got != r {
		t.Fatalf("GetRoom case/whitespace lookup failed: (%v, %v)", got, ok)
	}

	// Lookup rejects control bytes, punctuation, spaces inside code, and non-ASCII runes.
	for _, bad := range []string{
		"",
		"   ",
		"AB 23CD",
		"AB-23C",
		"AB_23C",
		"AB23\x00D",
		"AB23ÉD",
		"AB23CD/..",
		"AB23CD?x=1",
	} {
		if isSafeLookupCode(NormalizeRoomCode(bad)) {
			t.Errorf("isSafeLookupCode(%q) = true, want false", bad)
		}
		if _, ok := h.GetRoom(bad); ok {
			t.Errorf("GetRoom(%q) = true, want false", bad)
		}
	}
}

func TestHubHardenR263ConcurrentCloseAndSweepRace(t *testing.T) {
	quiz := r263HubQuiz()
	h := NewHubWithMaxRooms(20*time.Millisecond, 5*time.Millisecond, 8)

	var gen atomic.Uint64
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		n := gen.Add(1)
		if n%7 == 0 {
			return "AB23C", nil // invalid length
		}
		return generateRoomCode(RoomCodeLength)
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				r, err := h.CreateRoom(quiz)
				if err == nil {
					if (id+i)%3 == 0 {
						r.connectedClients.Store(1)
					}
					if (id+i)%2 == 0 {
						r.lastActivityUnixNano.Store(time.Now().UTC().Add(-time.Second).UnixNano())
					}
					_, _ = h.GetRoom(strings.ToLower(r.Code))
				}
				if i%3 == 0 {
					_ = h.SweepExpired()
				}
			}
		}(g)
	}

	time.Sleep(10 * time.Millisecond)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Close()
		}()
	}
	wg.Wait()

	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom after concurrent Close = %v, want ErrRoomClosed", err)
	}
}
