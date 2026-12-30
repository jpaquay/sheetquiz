package game

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHubRoomCodeValidationAndLookupGuards(t *testing.T) {
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("expected error for generateRoomCode(-1)")
	}
	if got, err := generateRoomCode(0); err != nil || got != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", got, err)
	}

	if got := NormalizeRoomCode("  ab2c3d\t\n"); got != "AB2C3D" {
		t.Fatalf("NormalizeRoomCode = %q, want AB2C3D", got)
	}

	for _, valid := range []string{"ABCDEF", "234567", "A2B3C4", "ZYXW98"} {
		if !IsValidRoomCode(valid) {
			t.Fatalf("IsValidRoomCode(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{
		"",
		"ABCDE",   // too short
		"ABCDEFG", // too long
		"abcdef",  // lowercase (must normalize first)
		" ABCDE",  // whitespace
		"ABCDE0",  // ambiguous 0
		"ABCDEO",  // ambiguous O
		"ABCDE1",  // ambiguous 1
		"ABCDEI",  // ambiguous I
		"ABCDEL",  // ambiguous L
		"ABC-DE",  // punctuation
		"ABC\nDE", // control char
		"ABÉDEF",  // non-ASCII
	} {
		if IsValidRoomCode(invalid) {
			t.Fatalf("IsValidRoomCode(%q) = true, want false", invalid)
		}
	}

	hub := NewHub(5*time.Minute, time.Hour)
	defer hub.Close()
	for _, bad := range []string{
		"",
		"   ",
		"../../etc/passwd",
		"ABC\r\nDEF",
		"ABC<script>",
		strings.Repeat("A", maxLookupRoomCodeLen+1),
		"ABÉDEF",
		"ABC DEF",
	} {
		if got, ok := hub.GetRoom(bad); ok || got != nil {
			t.Fatalf("GetRoom(%q) = (%v, %v), want (nil, false)", bad, got, ok)
		}
	}
}

func TestHubRoomCodeCollisionRetryAndExhaustion(t *testing.T) {
	quiz := newTestQuizSpec()

	t.Run("succeeds on final retry after collisions", func(t *testing.T) {
		hub := NewHub(5*time.Minute, time.Hour)
		defer hub.Close()

		existing, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom seed: %v", err)
		}

		const freshCode = "Z9Y8X7"
		var calls atomic.Int32
		hub.mu.Lock()
		hub.codeGen = func(length int) (string, error) {
			if length != RoomCodeLength {
				t.Errorf("codeGen length = %d, want %d", length, RoomCodeLength)
			}
			n := int(calls.Add(1))
			if n < MaxRoomCodeRetries {
				return existing.Code, nil
			}
			return strings.ToLower(freshCode), nil // also verify normalization
		}
		hub.mu.Unlock()

		got, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom after retries failed: %v", err)
		}
		if got.Code != freshCode {
			t.Fatalf("room.Code = %q, want %q", got.Code, freshCode)
		}
		if calls.Load() != MaxRoomCodeRetries {
			t.Fatalf("codeGen calls = %d, want %d", calls.Load(), MaxRoomCodeRetries)
		}
	})

	t.Run("exhausts retries and returns ErrRoomCodeExhausted", func(t *testing.T) {
		hub := NewHub(5*time.Minute, time.Hour)
		defer hub.Close()

		existing, err := hub.CreateRoom(quiz)
		if err != nil {
			t.Fatalf("CreateRoom seed: %v", err)
		}

		var calls atomic.Int32
		hub.mu.Lock()
		hub.codeGen = func(int) (string, error) {
			calls.Add(1)
			return existing.Code, nil
		}
		hub.mu.Unlock()

		r, err := hub.CreateRoom(quiz)
		if !errors.Is(err, ErrRoomCodeExhausted) || r != nil {
			t.Fatalf("CreateRoom = (%v, %v), want (nil, ErrRoomCodeExhausted)", r, err)
		}
		if calls.Load() != MaxRoomCodeRetries {
			t.Fatalf("codeGen calls = %d, want %d", calls.Load(), MaxRoomCodeRetries)
		}
		hub.mu.RLock()
		count := len(hub.rooms)
		hub.mu.RUnlock()
		if count != 1 {
			t.Fatalf("hub rooms count = %d, want 1", count)
		}
	})

	t.Run("propagates generator error immediately", func(t *testing.T) {
		hub := NewHub(5*time.Minute, time.Hour)
		defer hub.Close()

		sentinel := errors.New("entropy source failed")
		var calls atomic.Int32
		hub.mu.Lock()
		hub.codeGen = func(int) (string, error) {
			calls.Add(1)
			return "", sentinel
		}
		hub.mu.Unlock()

		if _, err := hub.CreateRoom(quiz); !errors.Is(err, sentinel) {
			t.Fatalf("CreateRoom err = %v, want %v", err, sentinel)
		}
		if calls.Load() != 1 {
			t.Fatalf("codeGen calls = %d, want 1", calls.Load())
		}
	})

	t.Run("rejects invalid generated codes", func(t *testing.T) {
		for _, bad := range []string{"", "   ", "SHORT", "TOOLONG", "BAD0IL"} {
			hub := NewHub(5*time.Minute, time.Hour)
			hub.mu.Lock()
			hub.codeGen = func(int) (string, error) {
				return bad, nil
			}
			hub.mu.Unlock()

			if r, err := hub.CreateRoom(quiz); err == nil || r != nil {
				hub.Close()
				t.Fatalf("CreateRoom with invalid code %q = (%v, %v), want error", bad, r, err)
			}
			hub.mu.RLock()
			count := len(hub.rooms)
			hub.mu.RUnlock()
			hub.Close()
			if count != 0 {
				t.Fatalf("hub rooms count after invalid code %q = %d, want 0", bad, count)
			}
		}
	})

	t.Run("concurrent creation under forced collisions", func(t *testing.T) {
		hub := NewHubWithMaxRooms(5*time.Minute, time.Hour, 50)
		defer hub.Close()

		pool := []string{"AAA222", "BBB333", "CCC444", "DDD555"}
		var cursor atomic.Int64
		hub.mu.Lock()
		hub.codeGen = func(int) (string, error) {
			idx := int(cursor.Add(1)-1) % len(pool)
			return pool[idx], nil
		}
		hub.mu.Unlock()

		var (
			mu        sync.Mutex
			created   = make(map[string]struct{})
			exhausted atomic.Int32
			otherErrs atomic.Int32
			wg        sync.WaitGroup
		)
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := hub.CreateRoom(quiz)
				if err != nil {
					if errors.Is(err, ErrRoomCodeExhausted) {
						exhausted.Add(1)
					} else {
						otherErrs.Add(1)
						t.Errorf("unexpected CreateRoom err: %v", err)
					}
					return
				}
				mu.Lock()
				if _, dup := created[r.Code]; dup {
					t.Errorf("duplicate room code allocated: %q", r.Code)
				}
				created[r.Code] = struct{}{}
				mu.Unlock()
			}()
		}
		wg.Wait()

		if otherErrs.Load() != 0 {
			t.Fatalf("unexpected CreateRoom errors: %d", otherErrs.Load())
		}
		if len(created) != len(pool) {
			t.Fatalf("created unique rooms = %d, want %d (%v)", len(created), len(pool), created)
		}
		if exhausted.Load() != int32(12-len(pool)) {
			t.Fatalf("exhausted count = %d, want %d", exhausted.Load(), 12-len(pool))
		}
	})
}

func TestLeaderboardAndPodiumStatsEdgeCases(t *testing.T) {
	// buildWebhookPayload: nil standings serializes as [] and omits internal IDs.
	rawEmpty, err := buildWebhookPayload("ABC234", "Empty Quiz", nil)
	if err != nil {
		t.Fatalf("buildWebhookPayload(nil): %v", err)
	}
	if !strings.Contains(string(rawEmpty), `"standings":[]`) {
		t.Fatalf("expected empty JSON array for standings, got %s", rawEmpty)
	}

	rawPopulated, err := buildWebhookPayload("ABC234", "Populated", []PlayerState{
		{ID: "secret-internal-id", PublicID: "pub-1", Name: "Alice", Score: 1000, Streak: 2, Connected: true},
	})
	if err != nil {
		t.Fatalf("buildWebhookPayload(populated): %v", err)
	}
	if strings.Contains(string(rawPopulated), "secret-internal-id") || strings.Contains(string(rawPopulated), "pub-1") {
		t.Fatalf("webhook payload leaked internal or public ID: %s", rawPopulated)
	}
	var parsed struct {
		Standings []WebhookStanding `json:"standings"`
	}
	if err := json.Unmarshal(rawPopulated, &parsed); err != nil {
		t.Fatalf("unmarshal webhook payload: %v", err)
	}
	if len(parsed.Standings) != 1 || parsed.Standings[0].Rank != 1 || parsed.Standings[0].Score != 1000 {
		t.Fatalf("unexpected webhook standings: %+v", parsed.Standings)
	}

	// computePodiumStats ignores out-of-range and duplicate CompletedOrder entries.
	quiz := newTestQuizSpec()
	r := NewRoom("POD234", quiz)
	r.Start(context.Background())
	defer r.Stop()

	p1, err := r.JoinPlayer(context.Background(), "SameName")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := r.JoinPlayer(context.Background(), "SameName")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	// Mutate actor-owned fields before/outside concurrent readers (safe on direct room state helper check).
	r2 := NewRoom("POD235", quiz)
	r2.Players[p1.ID] = &PlayerState{
		ID:       p1.ID,
		PublicID: "pub-b",
		Name:     "SameName",
		Score:    500,
		Answers:  map[int]RoundAnswer{0: {Correct: true, Points: 500, ResponseMs: 1200}},
	}
	r2.Players[p2.ID] = &PlayerState{
		ID:       p2.ID,
		PublicID: "pub-a",
		Name:     "SameName",
		Score:    500,
		Answers:  map[int]RoundAnswer{0: {Correct: true, Points: 500, ResponseMs: 1200}},
	}
	r2.CompletedOrder = []int{-1, 0, 0, 999}

	stats := r2.computePodiumStats()
	if stats.TotalQuestionsPlayed != 1 {
		t.Fatalf("TotalQuestionsPlayed = %d, want 1 (ignoring invalid/duplicate CompletedOrder)", stats.TotalQuestionsPlayed)
	}
	if stats.AvgAccuracyPct != 100 {
		t.Fatalf("AvgAccuracyPct = %d, want 100", stats.AvgAccuracyPct)
	}
	if stats.FastestPlayer == nil || stats.FastestPlayer.ID != "pub-a" {
		t.Fatalf("expected deterministic tie-break on PublicID pub-a, got %+v", stats.FastestPlayer)
	}
	lb := r2.sortedLeaderboardRaw()
	if len(lb) != 2 || lb[0].PublicID != "pub-a" || lb[1].PublicID != "pub-b" {
		t.Fatalf("expected deterministic leaderboard tie-break [pub-a, pub-b], got %+v", lb)
	}
}

func TestWebhookSummaryJSONEscapingEmptyAndTies(t *testing.T) {
	// Both nil and empty slice serialize standings as [] (never null).
	for _, tc := range []struct {
		name string
		in   []PlayerState
	}{
		{"nil slice", nil},
		{"empty slice", []PlayerState{}},
	} {
		raw, err := buildWebhookPayload("EMP001", "<script>alert('x')</script> & \"=1+1\"\u2028\u2029", tc.in)
		if err != nil {
			t.Fatalf("%s: buildWebhookPayload: %v", tc.name, err)
		}
		s := string(raw)
		if !strings.Contains(s, `"standings":[]`) {
			t.Fatalf("%s: expected empty standings array, got %s", tc.name, s)
		}
		if strings.Contains(s, "<script>") || strings.ContainsRune(s, '\u2028') || strings.ContainsRune(s, '\u2029') {
			t.Fatalf("%s: JSON payload did not escape HTML/line separators: %s", tc.name, s)
		}
	}

	// Deterministic tie-break ordering + full JSON round-trip with Unicode and special chars.
	quiz := newTestQuizSpec()
	r := NewRoom("TIE234", quiz)
	r.Start(context.Background())
	defer r.Stop()

	names := []string{
		`Zoë`,
		`<img src=x> & "quote"`,
		`=SUM(A1:A2)`,
		`Same`,
		`Same`,
	}
	for _, name := range names {
		if _, err := r.JoinPlayer(context.Background(), name); err != nil {
			t.Fatalf("JoinPlayer(%q): %v", name, err)
		}
	}

	var wg sync.WaitGroup
	var snapshots [8][]PlayerState
	for i := range snapshots {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			st, err := r.Standings(context.Background())
			if err != nil {
				t.Errorf("Standings[%d]: %v", idx, err)
				return
			}
			snapshots[idx] = st
		}(i)
	}
	wg.Wait()

	wantNames := []string{`<img src=x> & "quote"`, `=SUM(A1:A2)`, `Same`, `Same #2`, `Zoë`}
	for idx, st := range snapshots {
		if len(st) != len(wantNames) {
			t.Fatalf("Standings[%d] len = %d, want %d", idx, len(st), len(wantNames))
		}
		raw, err := buildWebhookPayload(r.Code, "Été 2026 <quiz>", st)
		if err != nil {
			t.Fatalf("buildWebhookPayload[%d]: %v", idx, err)
		}
		if strings.Contains(string(raw), "<img") || strings.Contains(string(raw), "<quiz>") {
			t.Fatalf("un-escaped HTML in webhook JSON: %s", raw)
		}
		var parsed struct {
			RoomCode  string            `json:"room_code"`
			QuizTitle string            `json:"quiz_title"`
			EndedAt   string            `json:"ended_at"`
			Standings []WebhookStanding `json:"standings"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("unmarshal webhook JSON: %v", err)
		}
		if parsed.RoomCode != r.Code || parsed.QuizTitle != "Été 2026 <quiz>" || parsed.EndedAt == "" {
			t.Fatalf("unexpected webhook envelope: %+v", parsed)
		}
		for i, want := range wantNames {
			if parsed.Standings[i].Rank != i+1 || parsed.Standings[i].Name != want || parsed.Standings[i].Score != 0 {
				t.Fatalf("Standings[%d][%d] = %+v, want rank=%d name=%q score=0", idx, i, parsed.Standings[i], i+1, want)
			}
		}
	}
}
