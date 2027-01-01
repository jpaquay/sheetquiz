package game

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r76TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-hub-r76",
		Title:   "Hub R76 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestHubHardenR76ConstructorDefaultsAndBounds(t *testing.T) {
	cases := []struct {
		name         string
		ttl          time.Duration
		gcInterval   time.Duration
		maxRooms     int
		wantTTL      time.Duration
		wantEmptyTTL time.Duration
		wantMaxRooms int
	}{
		{
			name:         "all_zero_defaults",
			wantTTL:      30 * time.Minute,
			wantEmptyTTL: DefaultEmptyRoomTTL,
			wantMaxRooms: DefaultMaxRooms,
		},
		{
			name:         "all_negative_defaults",
			ttl:          -time.Second,
			gcInterval:   -time.Minute,
			maxRooms:     -10,
			wantTTL:      30 * time.Minute,
			wantEmptyTTL: DefaultEmptyRoomTTL,
			wantMaxRooms: DefaultMaxRooms,
		},
		{
			name:         "short_ttl_clamps_empty_ttl",
			ttl:          2 * time.Minute,
			gcInterval:   time.Hour,
			maxRooms:     5,
			wantTTL:      2 * time.Minute,
			wantEmptyTTL: 2 * time.Minute,
			wantMaxRooms: 5,
		},
		{
			name:         "long_ttl_keeps_default_empty_ttl",
			ttl:          2 * time.Hour,
			gcInterval:   time.Hour,
			maxRooms:     10,
			wantTTL:      2 * time.Hour,
			wantEmptyTTL: DefaultEmptyRoomTTL,
			wantMaxRooms: 10,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewHubWithMaxRooms(tc.ttl, tc.gcInterval, tc.maxRooms)
			defer h.Close()

			if h.ttl != tc.wantTTL {
				t.Fatalf("ttl = %v, want %v", h.ttl, tc.wantTTL)
			}
			if h.emptyTTL != tc.wantEmptyTTL {
				t.Fatalf("emptyTTL = %v, want %v", h.emptyTTL, tc.wantEmptyTTL)
			}
			if h.maxRooms != tc.wantMaxRooms {
				t.Fatalf("maxRooms = %d, want %d", h.maxRooms, tc.wantMaxRooms)
			}
		})
	}

	// NewHub uses DefaultMaxRooms.
	h := NewHub(0, time.Hour)
	defer h.Close()
	if h.maxRooms != DefaultMaxRooms {
		t.Fatalf("NewHub maxRooms = %d, want %d", h.maxRooms, DefaultMaxRooms)
	}
}

func TestHubHardenR76RoomCodeNormalizationAndValidationTable(t *testing.T) {
	normCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"  ab23cd \t\n", "AB23CD"},
		{"XyZ9", "XYZ9"},
	}
	for _, tc := range normCases {
		if got := NormalizeRoomCode(tc.in); got != tc.want {
			t.Fatalf("NormalizeRoomCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	validCases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"len_5", "ABCDE", false},
		{"len_7", "ABCDEFG", false},
		{"valid_alpha_digits", "AB23CD", true},
		{"valid_all_digits_allowed", "234567", true},
		{"reject_zero", "AB03CD", false},
		{"reject_O", "ABO3CD", false},
		{"reject_one", "AB13CD", false},
		{"reject_I", "ABI3CD", false},
		{"reject_L", "ABL3CD", false},
		{"reject_lowercase", "ab23cd", false},
		{"reject_hyphen", "AB-3CD", false},
		{"reject_space", "AB 3CD", false},
		{"reject_non_ascii", "ABé3CD", false},
	}
	for _, tc := range validCases {
		t.Run("valid_"+tc.name, func(t *testing.T) {
			if got := IsValidRoomCode(tc.in); got != tc.want {
				t.Fatalf("IsValidRoomCode(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	// Verify every rune in roomCodeAlphabet yields a valid RoomCodeLength code.
	for i := 0; i < len(roomCodeAlphabet); i++ {
		code := strings.Repeat(string(roomCodeAlphabet[i]), RoomCodeLength)
		if !IsValidRoomCode(code) {
			t.Fatalf("expected alphabet char %q code %q to be valid", roomCodeAlphabet[i], code)
		}
	}

	lookupCases := []struct {
		name string
		in   string
		want bool
	}{
		{"empty", "", false},
		{"len_1", "A", true},
		{"allows_ambiguous_chars", "0O1ILZ", true},
		{"exact_max_len_32", strings.Repeat("A", maxLookupRoomCodeLen), true},
		{"over_max_len_33", strings.Repeat("A", maxLookupRoomCodeLen+1), false},
		{"reject_lowercase", "abc123", false},
		{"reject_hyphen", "ABC-123", false},
		{"reject_underscore", "ABC_123", false},
		{"reject_slash", "ABC/12", false},
		{"reject_space", "ABC 12", false},
		{"reject_nul", "ABC\x0012", false},
		{"reject_non_ascii", "ABÇ123", false},
	}
	for _, tc := range lookupCases {
		t.Run("lookup_"+tc.name, func(t *testing.T) {
			if got := isSafeLookupCode(tc.in); got != tc.want {
				t.Fatalf("isSafeLookupCode(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	// generateRoomCode boundaries.
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("generateRoomCode(-1) expected error")
	}
	if code, err := generateRoomCode(0); err != nil || code != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", code, err)
	}
	code, err := generateRoomCode(RoomCodeLength)
	if err != nil || !IsValidRoomCode(code) {
		t.Fatalf("generateRoomCode(%d) = (%q, %v), want valid code", RoomCodeLength, code, err)
	}
}

func TestHubHardenR76CreateRoomErrorAndRetryPaths(t *testing.T) {
	sentinel := errors.New("rng unavailable")

	t.Run("nil_quiz", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		defer h.Close()
		if _, err := h.CreateRoom(nil); err == nil {
			t.Fatal("CreateRoom(nil) expected error")
		}
	})

	t.Run("closed_hub", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		h.Close()
		h.Close() // idempotent
		if _, err := h.CreateRoom(r76TestQuiz()); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("CreateRoom after Close err = %v, want ErrRoomClosed", err)
		}
	})

	t.Run("nil_codegen_fallback", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		defer h.Close()
		h.codeGen = nil
		r, err := h.CreateRoom(r76TestQuiz())
		if err != nil {
			t.Fatalf("CreateRoom with nil codeGen: %v", err)
		}
		if !IsValidRoomCode(r.Code) {
			t.Fatalf("generated code %q invalid", r.Code)
		}
	})

	t.Run("codegen_error_propagates", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		defer h.Close()
		h.codeGen = func(int) (string, error) { return "", sentinel }
		if _, err := h.CreateRoom(r76TestQuiz()); !errors.Is(err, sentinel) {
			t.Fatalf("CreateRoom err = %v, want %v", err, sentinel)
		}
	})

	t.Run("codegen_invalid_code_rejected", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		defer h.Close()
		for _, bad := range []string{"", "SHORT", "AB01IL", "AB-23C", "ABCDEFGH"} {
			h.codeGen = func(int) (string, error) { return bad, nil }
			if _, err := h.CreateRoom(r76TestQuiz()); err == nil {
				t.Fatalf("CreateRoom accepted invalid generated code %q", bad)
			}
		}
	})

	t.Run("lowercase_code_normalized_and_retry_exhaustion", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
		defer h.Close()

		calls := 0
		h.codeGen = func(int) (string, error) {
			calls++
			if calls <= 2 {
				return "ab23cd", nil
			}
			return "  ef45gh ", nil
		}
		r1, err := h.CreateRoom(r76TestQuiz())
		if err != nil || r1.Code != "AB23CD" {
			t.Fatalf("r1 = (%v, %v), want AB23CD", r1, err)
		}
		if got, ok := h.GetRoom(" ab23cd "); !ok || got != r1 {
			t.Fatalf("GetRoom case-insensitive lookup failed: (%v, %v)", got, ok)
		}
		if _, ok := h.GetRoom("AB-23CD"); ok {
			t.Fatal("GetRoom must reject unsafe lookup code")
		}

		// One collision on "ab23cd", then succeeds with "EF45GH".
		r2, err := h.CreateRoom(r76TestQuiz())
		if err != nil || r2.Code != "EF45GH" {
			t.Fatalf("r2 = (%v, %v), want EF45GH", r2, err)
		}

		// Constant collision exhausts MaxRoomCodeRetries.
		collCalls := 0
		h.codeGen = func(int) (string, error) {
			collCalls++
			return "AB23CD", nil
		}
		if _, err := h.CreateRoom(r76TestQuiz()); !errors.Is(err, ErrRoomCodeExhausted) {
			t.Fatalf("CreateRoom exhaustion err = %v, want ErrRoomCodeExhausted", err)
		}
		if collCalls != MaxRoomCodeRetries {
			t.Fatalf("collision retries = %d, want %d", collCalls, MaxRoomCodeRetries)
		}
	})

	t.Run("max_rooms_blocks_active_and_reclaims_expired", func(t *testing.T) {
		h := NewHubWithMaxRooms(time.Hour, time.Hour, 1)
		defer h.Close()

		r1, err := h.CreateRoom(r76TestQuiz())
		if err != nil {
			t.Fatalf("CreateRoom r1: %v", err)
		}
		if _, err := h.CreateRoom(r76TestQuiz()); !errors.Is(err, ErrTooManyRooms) {
			t.Fatalf("CreateRoom at cap err = %v, want ErrTooManyRooms", err)
		}

		// Age r1 past emptyTTL; next CreateRoom should evict it and succeed.
		r1.lastActivityUnixNano.Store(time.Now().UTC().Add(-(DefaultEmptyRoomTTL + time.Second)).UnixNano())
		r2, err := h.CreateRoom(r76TestQuiz())
		if err != nil {
			t.Fatalf("CreateRoom after expiry failed: %v", err)
		}
		if r2.Code == r1.Code {
			t.Fatalf("expected evicted room %s to be replaced", r1.Code)
		}
		if _, ok := h.GetRoom(r1.Code); ok {
			t.Fatalf("expired room %s should have been removed", r1.Code)
		}
	})
}

func TestHubHardenR76ConcurrentCreateLookupSweepRace(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 24)
	defer h.Close()

	quiz := r76TestQuiz()
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if r, err := h.CreateRoom(quiz); err == nil {
					_, _ = h.GetRoom(" " + strings.ToLower(r.Code) + " ")
				}
				_, _ = h.GetRoom("BAD-CODE")
				_ = h.SweepExpired()
			}
		}()
	}
	wg.Wait()
}
