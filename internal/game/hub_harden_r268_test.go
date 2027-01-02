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

func r268HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r268-id",
		Title:   "Hub R268 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R268?",
				Options:      []string{"North", "South"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
		},
	}
}

func TestHubHardenR268AlphabetExclusionsAndUnicodeTrimLookup(t *testing.T) {
	// Every visually ambiguous character must be excluded from roomCodeAlphabet and rejected by IsValidRoomCode.
	for _, ch := range []byte{'0', 'O', '1', 'I', 'L'} {
		if strings.IndexByte(roomCodeAlphabet, ch) >= 0 {
			t.Fatalf("roomCodeAlphabet must exclude %q", ch)
		}
		bad := "AB23C" + string(ch)
		if IsValidRoomCode(bad) {
			t.Errorf("IsValidRoomCode(%q) = true, want false", bad)
		}
	}

	// Lowercase, wrong length, punctuation, and non-ASCII runes must fail IsValidRoomCode.
	for _, bad := range []string{"", "ab23cd", "AB23C", "AB23CDE", "AB23-D", "AB23ÉD", "AB23 D"} {
		if IsValidRoomCode(bad) {
			t.Errorf("IsValidRoomCode(%q) = true, want false", bad)
		}
	}

	// generateRoomCode must emit only valid alphabet codes across many samples.
	for range 64 {
		c, err := generateRoomCode(RoomCodeLength)
		if err != nil {
			t.Fatalf("generateRoomCode: %v", err)
		}
		if !IsValidRoomCode(c) {
			t.Fatalf("generateRoomCode produced invalid code %q", c)
		}
	}

	// GetRoom trims Unicode whitespace (NBSP, \v, \f, \r, \n) and uppercases before lookup.
	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 4)
	defer h.Close()
	r, err := h.CreateRoom(r268HubQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	for _, wrapped := range []string{
		"\u00a0" + strings.ToLower(r.Code) + "\u00a0",
		"\v\f" + strings.ToLower(r.Code) + "\r\n",
	} {
		got, ok := h.GetRoom(wrapped)
		if !ok || got != r {
			t.Errorf("GetRoom(%q) = (%v, %v), want (%v, true)", wrapped, got, ok, r)
		}
	}

	// Non-ASCII letters inside or around safe length fail isSafeLookupCode.
	for _, bad := range []string{"\u200b" + r.Code, r.Code + "\u202e", "ＡＢ２３ＣＤ", "AB23C\x7f"} {
		if isSafeLookupCode(NormalizeRoomCode(bad)) {
			t.Errorf("isSafeLookupCode(%q) = true, want false", bad)
		}
		if _, ok := h.GetRoom(bad); ok {
			t.Errorf("GetRoom(%q) = true, want false", bad)
		}
	}
}

func TestHubHardenR268EmptyTTLTransitionClosedPrecedenceAndRetryNormalize(t *testing.T) {
	quiz := r268HubQuiz()
	h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 1)

	// Lowercase collision followed by mixed-case unique code retries and registers canonical uppercase.
	r1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom r1: %v", err)
	}
	h.mu.Lock()
	h.maxRooms = 2
	attempts := []string{strings.ToLower(r1.Code), " \t" + r1.Code + "\n", "jk23mn"}
	var callIdx int
	h.codeGen = func(int) (string, error) {
		c := attempts[callIdx]
		callIdx++
		return c, nil
	}
	h.mu.Unlock()

	r2, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom r2: %v", err)
	}
	if r2.Code != "JK23MN" || callIdx != 3 {
		t.Fatalf("r2.Code=%q callIdx=%d, want JK23MN and 3", r2.Code, callIdx)
	}

	// Room idle between emptyTTL and ttl survives while connected, then is swept once client disconnects.
	r1.connectedClients.Store(1)
	r1.lastActivityUnixNano.Store(time.Now().UTC().Add(-(DefaultEmptyRoomTTL + 30*time.Second)).UnixNano())
	if swept := h.SweepExpired(); swept != 0 {
		t.Fatalf("connected room swept prematurely (%d)", swept)
	}
	r1.connectedClients.Store(0)
	if swept := h.SweepExpired(); swept != 1 {
		t.Fatalf("disconnected room past emptyTTL swept = %d, want 1", swept)
	}
	select {
	case <-r1.Done():
	default:
		t.Fatalf("swept room %s Done() not closed", r1.Code)
	}

	// Close stops remaining room and takes precedence over maxRooms capacity check.
	h.Close()
	if _, ok := h.GetRoom(r2.Code); ok {
		t.Fatalf("room %s still present after Close()", r2.Code)
	}
	select {
	case <-r2.Done():
	default:
		t.Fatalf("room %s Done() not closed after Hub.Close()", r2.Code)
	}
	h.mu.Lock()
	h.maxRooms = 0
	h.mu.Unlock()
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom on closed full hub = %v, want ErrRoomClosed", err)
	}
}

func TestHubHardenR268ConcurrentGCLoopConnectToggleAndCloseRace(t *testing.T) {
	quiz := r268HubQuiz()
	h := NewHubWithMaxRooms(12*time.Millisecond, 2*time.Millisecond, 6)

	var created atomic.Int64
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 30 {
				r, err := h.CreateRoom(quiz)
				if err == nil {
					created.Add(1)
					if (id+i)%2 == 0 {
						r.connectedClients.Store(1)
						r.lastActivityUnixNano.Store(time.Now().UTC().Add(-5 * time.Millisecond).UnixNano())
						r.connectedClients.Store(0)
					} else {
						r.lastActivityUnixNano.Store(time.Now().UTC().Add(-50 * time.Millisecond).UnixNano())
					}
					_, _ = h.GetRoom("\u00a0" + strings.ToLower(r.Code) + "\t")
				}
				if i%3 == 0 {
					_ = h.SweepExpired()
				}
			}
		}(g)
	}

	time.Sleep(15 * time.Millisecond)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Close()
		}()
	}
	wg.Wait()

	if created.Load() == 0 {
		t.Fatal("expected at least one room created during race stress")
	}
	if swept := h.SweepExpired(); swept != 0 {
		t.Fatalf("SweepExpired after Close = %d, want 0", swept)
	}
}
