package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func deterministicCodeAt(n int64) string {
	alpha := roomCodeAlphabet
	base := int64(len(alpha))
	var buf [RoomCodeLength]byte
	for i := RoomCodeLength - 1; i >= 0; i-- {
		buf[i] = alpha[n%base]
		n /= base
	}
	return string(buf[:])
}

func TestHubEdgeCasesAndErrorPathsRace(t *testing.T) {
	t.Run("NewHubWithMaxRooms clamps non-positive args and caps emptyTTL", func(t *testing.T) {
		h := NewHubWithMaxRooms(-1, 0, -5)
		defer h.Close()
		if h.ttl != 30*time.Minute {
			t.Fatalf("ttl = %v, want 30m", h.ttl)
		}
		if h.emptyTTL != DefaultEmptyRoomTTL {
			t.Fatalf("emptyTTL = %v, want %v", h.emptyTTL, DefaultEmptyRoomTTL)
		}
		if h.maxRooms != DefaultMaxRooms {
			t.Fatalf("maxRooms = %d, want %d", h.maxRooms, DefaultMaxRooms)
		}

		hShort := NewHubWithMaxRooms(30*time.Second, time.Hour, 4)
		defer hShort.Close()
		if hShort.emptyTTL != 30*time.Second {
			t.Fatalf("short emptyTTL = %v, want 30s", hShort.emptyTTL)
		}
	})

	t.Run("CreateRoom falls back when codeGen is nil", func(t *testing.T) {
		h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 2)
		defer h.Close()
		h.mu.Lock()
		h.codeGen = nil
		h.mu.Unlock()

		r, err := h.CreateRoom(newTestQuizSpec())
		if err != nil {
			t.Fatalf("CreateRoom with nil codeGen: %v", err)
		}
		if !IsValidRoomCode(r.Code) {
			t.Fatalf("invalid generated room code: %q", r.Code)
		}
	})

	t.Run("CreateRoom at capacity without expired rooms returns ErrTooManyRooms", func(t *testing.T) {
		h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 2)
		defer h.Close()
		quiz := newTestQuizSpec()

		r1, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 1: %v", err)
		}
		r2, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 2: %v", err)
		}
		if r3, err := h.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) || r3 != nil {
			t.Fatalf("CreateRoom 3 = (%v, %v), want (nil, ErrTooManyRooms)", r3, err)
		}
		if _, ok := h.GetRoom(r1.Code); !ok {
			t.Fatalf("room %s unexpectedly evicted", r1.Code)
		}
		if _, ok := h.GetRoom(r2.Code); !ok {
			t.Fatalf("room %s unexpectedly evicted", r2.Code)
		}
	})

	t.Run("CreateRoom at capacity evicts emptyTTL-expired room inline", func(t *testing.T) {
		h := NewHubWithMaxRooms(30*time.Minute, time.Hour, 1)
		defer h.Close()
		quiz := newTestQuizSpec()

		r1, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 1: %v", err)
		}
		// Idle longer than DefaultEmptyRoomTTL (5m) but shorter than ttl (30m).
		setRoomLastActivity(r1, time.Now().UTC().Add(-(DefaultEmptyRoomTTL + time.Minute)))

		r2, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom 2 after inline emptyTTL eviction: %v", err)
		}
		waitForRoomDone(t, r1, 2*time.Second)
		if _, ok := h.GetRoom(r1.Code); ok {
			t.Fatalf("evicted room %s still in hub", r1.Code)
		}
		if _, ok := h.GetRoom(r2.Code); !ok {
			t.Fatalf("new room %s missing from hub", r2.Code)
		}
	})

	t.Run("CreateRoom propagates error after prior collisions without leaking", func(t *testing.T) {
		h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 4)
		defer h.Close()
		quiz := newTestQuizSpec()
		seed, err := h.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom seed: %v", err)
		}

		sentinel := errors.New("rng exhausted")
		var calls atomic.Int32
		h.mu.Lock()
		h.codeGen = func(int) (string, error) {
			if calls.Add(1) <= 3 {
				return seed.Code, nil
			}
			return "", sentinel
		}
		h.mu.Unlock()

		if r, err := h.CreateRoom(quiz); !errors.Is(err, sentinel) || r != nil {
			t.Fatalf("CreateRoom = (%v, %v), want (nil, %v)", r, err, sentinel)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("codeGen calls = %d, want 4", got)
		}
		h.mu.RLock()
		n := len(h.rooms)
		h.mu.RUnlock()
		if n != 1 {
			t.Fatalf("hub room count = %d, want 1", n)
		}
	})

	t.Run("GetRoom safe lookup boundaries", func(t *testing.T) {
		h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 4)
		defer h.Close()
		r, err := h.CreateRoom(newTestQuizSpec())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		if got, ok := h.GetRoom("  " + strings.ToLower(r.Code) + "\t"); !ok || got != r {
			t.Fatalf("normalized GetRoom(%q) failed", r.Code)
		}
		// Exact maxLookupRoomCodeLen alphanumeric code is a clean miss; +1 is rejected.
		if got, ok := h.GetRoom(strings.Repeat("A", maxLookupRoomCodeLen)); ok || got != nil {
			t.Fatalf("max-len lookup miss unexpected: (%v, %v)", got, ok)
		}
		if got, ok := h.GetRoom(strings.Repeat("A", maxLookupRoomCodeLen+1)); ok || got != nil {
			t.Fatalf("oversized lookup unexpected: (%v, %v)", got, ok)
		}
		// Ambiguous digits are allowed by isSafeLookupCode (clean miss) while symbols are rejected.
		if got, ok := h.GetRoom("0011II"); ok || got != nil {
			t.Fatalf("ambiguous lookup unexpected: (%v, %v)", got, ok)
		}
	})

	t.Run("concurrent CreateRoom GetRoom SweepExpired and Close race", func(t *testing.T) {
		const maxRooms = 8
		h := NewHubWithMaxRooms(10*time.Minute, time.Hour, maxRooms)
		quiz := newTestQuizSpec()

		var seq atomic.Int64
		h.mu.Lock()
		h.codeGen = func(int) (string, error) {
			return deterministicCodeAt(seq.Add(1)), nil
		}
		h.mu.Unlock()

		var (
			mu      sync.Mutex
			created []*Room
			wg      sync.WaitGroup
		)
		start := make(chan struct{})
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				for i := 0; i < 12; i++ {
					switch i % 3 {
					case 0:
						r, err := h.CreateRoom(quiz)
						if err == nil {
							mu.Lock()
							created = append(created, r)
							mu.Unlock()
							if i%2 == 0 {
								setRoomLastActivity(r, time.Now().UTC().Add(-15*time.Minute))
							}
						} else if !errors.Is(err, ErrTooManyRooms) && !errors.Is(err, ErrRoomClosed) {
							t.Errorf("g=%d i=%d unexpected CreateRoom err: %v", id, i, err)
						}
					case 1:
						_, _ = h.GetRoom(deterministicCodeAt(int64(id + i)))
						_, _ = h.GetRoom("../bad")
					default:
						_ = h.SweepExpired()
					}
				}
			}(g)
		}
		close(start)
		wg.Wait()

		h.Close()
		mu.Lock()
		all := created
		mu.Unlock()
		for _, r := range all {
			if !isChannelClosed(r.Done()) {
				t.Fatalf("room %s still running after Hub.Close()", r.Code)
			}
		}
		if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("CreateRoom after Close err = %v, want ErrRoomClosed", err)
		}
	})
}

func TestModelScoringAndOpenAnswerErrorPathsRace(t *testing.T) {
	t.Run("CalculateScore nanosecond and streak boundaries", func(t *testing.T) {
		if got := CalculateScore("speed", 0, time.Nanosecond, 1); got != 1000 {
			t.Fatalf("speed instant 1ns = %d, want 1000", got)
		}
		if got := CalculateScore("speed", time.Nanosecond, time.Nanosecond, 1); got != 500 {
			t.Fatalf("speed deadline 1ns = %d, want 500", got)
		}
		if got := CalculateScore("speed", 2*time.Nanosecond, time.Nanosecond, 6); got != 1000 {
			t.Fatalf("speed past 1ns with capped streak = %d, want 1000", got)
		}
		if got := CalculateScore("speed", -time.Hour, time.Minute, 5); got != 1400 {
			t.Fatalf("speed negative elapsed with streak 5 = %d, want 1400", got)
		}
		if got := CalculateScore("standard", 0, 0, math.MaxInt); got != 1500 {
			t.Fatalf("standard MaxInt streak = %d, want 1500", got)
		}
		if got := CalculateScore("standard", 0, 0, math.MinInt); got != 1000 {
			t.Fatalf("standard MinInt streak = %d, want 1000", got)
		}
	})

	t.Run("IsOpenAnswerCorrect numeric and text edge cases", func(t *testing.T) {
		numQ := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeNumber,
			AcceptedAnswers: []string{"-3.5", "100"},
			Tolerance:       0.1,
		}
		for _, bad := range []string{"", "   ", "inf", "-inf", "NaN", "abc", "3.7"} {
			if IsOpenAnswerCorrect(numQ, bad) {
				t.Fatalf("IsOpenAnswerCorrect(num, %q) = true, want false", bad)
			}
		}
		for _, good := range []string{"\u22123.5", " -3.45 ", "100.05", "1e2"} {
			if !IsOpenAnswerCorrect(numQ, good) {
				t.Fatalf("IsOpenAnswerCorrect(num, %q) = false, want true", good)
			}
		}

		// Empty/blank accepted answers never match.
		blankTextQ := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeText,
			AcceptedAnswers: []string{"", "   ", "!!!"},
		}
		if IsOpenAnswerCorrect(blankTextQ, "hello") {
			t.Fatal("blank accepted answers should not match non-empty text")
		}
		// Wait: empty normalized accepted answer == non-empty normalized guess -> false.
		if IsOpenAnswerCorrect(blankTextQ, "!!!") {
			t.Fatal("punctuation-only guess should fail because normGuess is empty")
		}

		textQ := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeText,
			AcceptedAnswers: []string{"Cœur d'Æther", "Straße"},
		}
		for _, good := range []string{"coeur d aether", "c\u0153ur\u200b d'\u00e6ther!", "STRASSE", "stra\u00dfe\ufeff"} {
			if !IsOpenAnswerCorrect(textQ, good) {
				t.Fatalf("IsOpenAnswerCorrect(text, %q) = false, want true", good)
			}
		}
	})

	t.Run("concurrent pure model helpers and JSON marshaling race safety", func(t *testing.T) {
		textQ := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeText,
			AcceptedAnswers: []string{"Café résumé", "Cœur"},
		}
		numQ := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeNumber,
			AcceptedAnswers: []string{"42"},
			Tolerance:       0.5,
		}
		correctIdx := 1
		syncMsg := StateSyncMsg{
			Type:           "state_sync",
			RoomCode:       "ABC234",
			QuizTitle:      "Bench Quiz",
			ScoringMode:    "speed",
			Phase:          PhaseQuestionReveal,
			IsHost:         true,
			QuestionIndex:  0,
			TotalQuestions: 5,
			Players:        []PlayerState{{ID: "pub-1", Name: "Alice", Score: 1200, Streak: 2, Connected: true}},
			Question: &PublicQuestion{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Capital of France?",
				Options:      []string{"Lyon", "Paris", "Marseille"},
				TimeSec:      20,
				CorrectIndex: &correctIdx,
			},
			Counts: []int{1, 5, 0},
		}

		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 64; i++ {
					_ = CalculateScore("speed", time.Duration(i)*100*time.Millisecond, 20*time.Second, (i%8)+1)
					if !IsOpenAnswerCorrect(textQ, "cafe\u0301 re\u0301sume\u0301") {
						t.Errorf("g=%d i=%d expected text match", id, i)
						return
					}
					if !IsOpenAnswerCorrect(numQ, "42.25") {
						t.Errorf("g=%d i=%d expected numeric match", id, i)
						return
					}
					_ = NormalizeRoomCode("  ab2c3d ")
					_ = IsValidRoomCode("AB2C3D")
					_ = isSafeLookupCode("AB2C3D")
					if _, err := json.Marshal(syncMsg); err != nil {
						t.Errorf("g=%d i=%d json.Marshal: %v", id, i, err)
						return
					}
				}
			}(g)
		}
		wg.Wait()
	})
}

func BenchmarkHubCreateAndGetRoom(b *testing.B) {
	quiz := newTestQuizSpec()
	h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 50)
	defer h.Close()

	var seq atomic.Int64
	h.mu.Lock()
	h.codeGen = func(int) (string, error) {
		return deterministicCodeAt(seq.Add(1)), nil
	}
	h.mu.Unlock()

	seed, err := h.CreateRoom(quiz)
	if err != nil {
		b.Fatalf("CreateRoom seed: %v", err)
	}

	b.Run("get_hit", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := h.GetRoom(seed.Code); !ok {
				b.Fatal("expected hit")
			}
		}
	})
	b.Run("get_hit_parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, ok := h.GetRoom(seed.Code); !ok {
					b.Fatal("expected hit")
				}
			}
		})
	})
	b.Run("get_miss_invalid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := h.GetRoom("../../bad"); ok {
				b.Fatal("expected miss")
			}
		}
	})
	b.Run("create_and_evict", func(b *testing.B) {
		hLocal := NewHubWithMaxRooms(10*time.Minute, time.Hour, 1)
		defer hLocal.Close()
		var localSeq atomic.Int64
		hLocal.mu.Lock()
		hLocal.codeGen = func(int) (string, error) {
			return deterministicCodeAt(localSeq.Add(1)), nil
		}
		hLocal.mu.Unlock()
		past := time.Now().UTC().Add(-15 * time.Minute)
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			r, err := hLocal.CreateRoom(quiz)
			if err != nil {
				b.Fatalf("CreateRoom: %v", err)
			}
			setRoomLastActivity(r, past)
		}
	})
}

func BenchmarkRoomCodeHelpers(b *testing.B) {
	b.Run("normalize", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = NormalizeRoomCode("  ab2c3d ")
		}
	})
	b.Run("validate", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = IsValidRoomCode("AB2C3D")
		}
	})
	b.Run("safe_lookup", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = isSafeLookupCode("AB2C3D")
		}
	})
}

func BenchmarkCalculateScore(b *testing.B) {
	b.Run("standard", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = CalculateScore("standard", 5*time.Second, 20*time.Second, (i%8)+1)
		}
	})
	b.Run("speed", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = CalculateScore("speed", 7*time.Second, 20*time.Second, (i%8)+1)
		}
	})
}

func BenchmarkIsOpenAnswerCorrect(b *testing.B) {
	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Alpha", "Cœur d'Æther", "Café résumé"},
	}
	wildcardQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*"},
	}
	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"-12.5", "42"},
		Tolerance:       0.5,
	}

	b.Run("text_accented", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !IsOpenAnswerCorrect(textQ, "cafe\u0301 re\u0301sume\u0301") {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("text_wildcard", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !IsOpenAnswerCorrect(wildcardQ, "any valid response") {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("number_tolerance", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !IsOpenAnswerCorrect(numQ, "42.25") {
				b.Fatal("expected match")
			}
		}
	})
	b.Run("number_invalid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if IsOpenAnswerCorrect(numQ, "not-a-number") {
				b.Fatal("expected miss")
			}
		}
	})
}

func BenchmarkRoomModelJSONMarshal(b *testing.B) {
	correctIdx := 1
	players := make([]PlayerState, 20)
	for i := range players {
		players[i] = PlayerState{
			ID:        fmt.Sprintf("pub-%02d", i),
			Name:      fmt.Sprintf("Player %d", i),
			Score:     1000 + i*150,
			Streak:    i % 6,
			Connected: true,
		}
	}
	stateSync := StateSyncMsg{
		Type:           "state_sync",
		RoomCode:       "ABC234",
		QuizTitle:      "Weekly Trivia",
		ScoringMode:    "speed",
		Phase:          PhaseQuestionReveal,
		IsHost:         true,
		QuestionIndex:  3,
		TotalQuestions: 10,
		Players:        players,
		Leaderboard:    players,
		Question: &PublicQuestion{
			Index:        3,
			Type:         sheets.QuestionTypeMCQ,
			Prompt:       "Which planet is closest to the Sun?",
			Options:      []string{"Venus", "Mercury", "Mars", "Earth"},
			TimeSec:      20,
			CorrectIndex: &correctIdx,
		},
		Counts: []int{2, 15, 2, 1},
	}
	reveal := RevealMsg{
		Type:         "reveal",
		CorrectIndex: 1,
		Counts:       []int{2, 15, 2, 1},
		Leaderboard:  players,
	}

	b.Run("state_sync", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := json.Marshal(stateSync); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("reveal", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := json.Marshal(reveal); err != nil {
				b.Fatal(err)
			}
		}
	})
}
