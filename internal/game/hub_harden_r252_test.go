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

func r252HubQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r252-id",
		Title:   "Hub R252 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R252?",
				Options:      []string{"Alpha", "Beta"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubHardenR252ZeroArgsShortTTLAndNilQuizOnClosedHub(t *testing.T) {
	// Zero constructor parameters apply documented defaults.
	zeroHub := NewHubWithMaxRooms(0, 0, 0)
	defer zeroHub.Close()
	if zeroHub.ttl != 30*time.Minute || zeroHub.emptyTTL != DefaultEmptyRoomTTL || zeroHub.maxRooms != DefaultMaxRooms {
		t.Fatalf("zero args produced ttl=%v emptyTTL=%v maxRooms=%d", zeroHub.ttl, zeroHub.emptyTTL, zeroHub.maxRooms)
	}

	// When ttl < DefaultEmptyRoomTTL, emptyTTL shrinks to match ttl.
	shortTTL := 45 * time.Second
	shortHub := NewHubWithMaxRooms(shortTTL, time.Hour, 3)
	defer shortHub.Close()
	if shortHub.ttl != shortTTL || shortHub.emptyTTL != shortTTL {
		t.Fatalf("short ttl produced ttl=%v emptyTTL=%v, want both %v", shortHub.ttl, shortHub.emptyTTL, shortTTL)
	}

	// nil quiz validation runs before the closed-hub check.
	closedHub := NewHub(time.Minute, time.Hour)
	closedHub.Close()
	if _, err := closedHub.CreateRoom(nil); err == nil || !strings.Contains(err.Error(), "quiz spec is required") {
		t.Fatalf("CreateRoom(nil) on closed hub = %v, want quiz spec is required", err)
	}
	if _, err := closedHub.CreateRoom(r252HubQuiz()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom(valid) on closed hub = %v, want ErrRoomClosed", err)
	}
}

func TestHubHardenR252NormalizedCodeGenCollisionAndUnicodeLookup(t *testing.T) {
	quiz := r252HubQuiz()
	h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 4)
	defer h.Close()

	// codeGen returning lowercase + surrounding whitespace normalizes before validation.
	seq := []string{"  ab23cd\t", "\nab23cd ", "  EF45GH  "}
	var idx int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		out := seq[idx]
		idx++
		return out, nil
	}
	h.mu.Unlock()

	r1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom r1: %v", err)
	}
	if r1.Code != "AB23CD" {
		t.Fatalf("r1.Code = %q, want AB23CD", r1.Code)
	}

	// Second call receives "ab23cd" (collides after normalization), retries, and gets EF45GH.
	r2, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom r2: %v", err)
	}
	if r2.Code != "EF45GH" || idx != 3 {
		t.Fatalf("r2.Code=%q idx=%d, want EF45GH and idx=3", r2.Code, idx)
	}

	// GetRoom trims Unicode whitespace (NBSP) and uppercases before lookup.
	got, ok := h.GetRoom("\u00a0ab23cd\u00a0")
	if !ok || got != r1 {
		t.Fatalf("GetRoom with NBSP = (%v, %v), want r1", got, ok)
	}

	// Non-ASCII lookalikes and control chars fail lookup cleanly.
	for _, bad := range []string{"AB23C\x00", "AB23C\nD", "ΑΒ23CD", "ＡＢ23CD"} {
		if _, ok := h.GetRoom(bad); ok {
			t.Errorf("GetRoom(%q) = true, want false", bad)
		}
	}
}

func TestHubHardenR252BatchCapEvictionStopsRoomsAndRetainsActive(t *testing.T) {
	quiz := r252HubQuiz()
	h := NewHubWithMaxRooms(20*time.Minute, time.Hour, 3)

	codes := []string{"JK23MN", "PQ45RS", "TV67WX", "YZ89AB", "CD23EF", "GH45JK"}
	var next int
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		c := codes[next]
		next++
		return c, nil
	}
	h.mu.Unlock()

	rEmptyExpired, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rEmptyExpired: %v", err)
	}
	rActiveExpired, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rActiveExpired: %v", err)
	}
	rActiveFresh, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rActiveFresh: %v", err)
	}

	now := time.Now().UTC()
	// (a) empty room past emptyTTL (5m) but below ttl (20m)
	rEmptyExpired.lastActivityUnixNano.Store(now.Add(-(DefaultEmptyRoomTTL + 30*time.Second)).UnixNano())
	// (b) connected room past full ttl (20m)
	rActiveExpired.connectedClients.Store(2)
	rActiveExpired.lastActivityUnixNano.Store(now.Add(-21 * time.Minute).UnixNano())
	// (c) connected room idle past emptyTTL but below full ttl
	rActiveFresh.connectedClients.Store(1)
	rActiveFresh.lastActivityUnixNano.Store(now.Add(-(DefaultEmptyRoomTTL + 30*time.Second)).UnixNano())

	// Single CreateRoom at capacity must evict BOTH (a) and (b) while preserving (c).
	rNew1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rNew1: %v", err)
	}
	if _, ok := h.GetRoom(rEmptyExpired.Code); ok {
		t.Errorf("expected empty expired room %s evicted", rEmptyExpired.Code)
	}
	if _, ok := h.GetRoom(rActiveExpired.Code); ok {
		t.Errorf("expected active expired room %s evicted", rActiveExpired.Code)
	}
	if _, ok := h.GetRoom(rActiveFresh.Code); !ok {
		t.Errorf("expected active fresh room %s retained", rActiveFresh.Code)
	}
	if _, ok := h.GetRoom(rNew1.Code); !ok {
		t.Errorf("expected new room %s present", rNew1.Code)
	}

	// Both evicted rooms must have their Done() channel closed.
	for _, evicted := range []*Room{rEmptyExpired, rActiveExpired} {
		select {
		case <-evicted.Done():
		default:
			t.Errorf("expected evicted room %s Done() closed", evicted.Code)
		}
	}

	// Two slots are now occupied (rActiveFresh, rNew1); one more succeeds, next hits ErrTooManyRooms.
	rNew2, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom rNew2: %v", err)
	}
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("expected ErrTooManyRooms at cap, got %v", err)
	}

	// Close stops all remaining active rooms.
	rActiveFresh.connectedClients.Store(0)
	rActiveExpired.connectedClients.Store(0)
	h.Close()
	for _, rem := range []*Room{rActiveFresh, rNew1, rNew2} {
		select {
		case <-rem.Done():
		default:
			t.Errorf("expected closed room %s Done() closed", rem.Code)
		}
	}
}

func TestHubHardenR252ConcurrentCollisionSweepAndMultiCloseRace(t *testing.T) {
	quiz := r252HubQuiz()
	h := NewHubWithMaxRooms(20*time.Millisecond, 5*time.Millisecond, 8)

	// Custom codeGen emits a small pool of lowercase/padded codes to maximize normalized collisions.
	pool := []string{
		"  ab23cd ", "ab23cd", "ef45gh\t", "\njk67mn",
		"pq89rs", "tv23wx", "yz45ab", "cd67ef",
		"gh89jk", "mn23pq",
	}
	var seq atomic.Uint64
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		i := seq.Add(1) - 1
		return pool[i%uint64(len(pool))], nil
	}
	h.mu.Unlock()

	var wg sync.WaitGroup
	var created atomic.Int64
	var exhausted atomic.Int64

	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if i%7 == 0 {
					_, _ = h.CreateRoom(nil)
					continue
				}
				r, err := h.CreateRoom(quiz)
				if err == nil {
					created.Add(1)
					if (id+i)%3 == 0 {
						r.lastActivityUnixNano.Store(time.Now().UTC().Add(-time.Minute).UnixNano())
					}
					_, _ = h.GetRoom("\u00a0" + strings.ToLower(r.Code) + "\u00a0")
				} else if errors.Is(err, ErrRoomCodeExhausted) {
					exhausted.Add(1)
				} else if !errors.Is(err, ErrTooManyRooms) && !errors.Is(err, ErrRoomClosed) {
					t.Errorf("unexpected CreateRoom err: %v", err)
				}
			}
		}(g)
	}

	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				_ = h.SweepExpired()
				_, _ = h.GetRoom("AB23C\x00")
				_, _ = h.GetRoom("ab23cd")
			}
		}()
	}

	// Race multiple concurrent Close calls while creators/sweepers are active.
	time.Sleep(15 * time.Millisecond)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h.Close()
		}()
	}

	wg.Wait()
	if created.Load() == 0 {
		t.Fatal("expected at least one room created")
	}
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("expected ErrRoomClosed after Close, got %v", err)
	}
	_ = exhausted.Load()
}
