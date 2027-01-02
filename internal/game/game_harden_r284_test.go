package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r284RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r284RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func makeR284Quiz(scoringMode string) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:          "R284 Quiz",
		Lang:           "en",
		ScoringMode:    scoringMode,
		DefaultTimeSec: 30,
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0 prompt",
				Options:      []string{"OptA", "OptB", "OptC"},
				CorrectIndex: 0,
				TimeSec:      30,
			},
			{
				Index:            1,
				Type:             sheets.QuestionTypeMCQ,
				Prompt:           "Q1 prompt",
				Options:          []string{"OptA", "OptB"},
				CorrectIndex:     1,
				PointsMultiplier: 2.0,
				TimeSec:          30,
			},
			{
				Index:           2,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Q2 text",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"cafe"},
				CorrectAnswer:   "cafe",
				TimeSec:         30,
			},
			{
				Index:        3,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     true,
				Prompt:       "Practice prompt",
				Options:      []string{"Yes", "No"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
		},
	}
}

func drainR284Frames(ch <-chan []byte) [][]byte {
	var out [][]byte
	for {
		select {
		case b, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, b)
		default:
			return out
		}
	}
}

func TestGameHardenR284RoomCodeAndLookupBounds(t *testing.T) {
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("expected error for negative room code length")
	}
	if code, err := generateRoomCode(0); err != nil || code != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", code, err)
	}
	code, err := generateRoomCode(RoomCodeLength)
	if err != nil || !IsValidRoomCode(code) {
		t.Fatalf("generateRoomCode(%d) = (%q, %v), want valid code", RoomCodeLength, code, err)
	}

	exactMax := strings.Repeat("A", maxLookupRoomCodeLen)
	overMax := strings.Repeat("A", maxLookupRoomCodeLen+1)
	if !isSafeLookupCode(exactMax) {
		t.Fatalf("expected length %d lookup code to be accepted", maxLookupRoomCodeLen)
	}
	if isSafeLookupCode(overMax) {
		t.Fatalf("expected length %d lookup code to be rejected", maxLookupRoomCodeLen+1)
	}
	for _, bad := range []string{"", "AB-123", "AB 123", "AB_123", "ABÉ123", "ab1234"} {
		if isSafeLookupCode(bad) {
			t.Errorf("isSafeLookupCode(%q) = true, want false", bad)
		}
	}

	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 1)
	defer h.Close()

	if _, err := h.CreateRoom(nil); err == nil {
		t.Fatal("expected error when creating room with nil quiz")
	}

	r1, err := h.CreateRoom(makeR284Quiz("fixed"))
	if err != nil {
		t.Fatalf("CreateRoom r1: %v", err)
	}
	// Mark r1 as idle past emptyTTL so capacity eviction reclaims it on the next CreateRoom.
	r1.lastActivityUnixNano.Store(time.Now().UTC().Add(-10 * time.Minute).UnixNano())

	h.mu.Lock()
	h.codeGen = nil // Verify fallback to generateRoomCode.
	h.mu.Unlock()

	r2, err := h.CreateRoom(makeR284Quiz("fixed"))
	if err != nil {
		t.Fatalf("CreateRoom r2 after evicting expired room: %v", err)
	}
	if r2.Code == r1.Code {
		// Acceptable only by vanishing probability; ensure r1 is stopped and gone.
		t.Logf("room codes matched (%s); verifying eviction replaced old instance", r2.Code)
	}
	got, ok := h.GetRoom(strings.ToLower("  " + r2.Code + "  "))
	if !ok || got != r2 {
		t.Fatalf("expected lookup to return new active room %s", r2.Code)
	}

	// Capacity full with active room must return ErrTooManyRooms.
	if _, err := h.CreateRoom(makeR284Quiz("fixed")); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom at capacity: got %v, want ErrTooManyRooms", err)
	}

	// Verify invalid generated code is rejected.
	h2 := NewHubWithMaxRooms(5*time.Minute, time.Hour, 2)
	defer h2.Close()
	h2.mu.Lock()
	h2.codeGen = func(int) (string, error) { return "BAD-!!", nil }
	h2.mu.Unlock()
	if _, err := h2.CreateRoom(makeR284Quiz("fixed")); err == nil {
		t.Fatal("expected error for invalid generated room code")
	}
}

func TestGameHardenR284OverrideActiveStreakAndPracticeZero(t *testing.T) {
	r := NewRoom("R284OV", makeR284Quiz("fixed"))
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p := &PlayerState{
		ID:        "p-override",
		PublicID:  "pub-override",
		Name:      "PlayerOne",
		Connected: true,
		Answers:   make(map[int]RoundAnswer),
	}
	r.Players[p.ID] = p

	// Q0 revealed wrong, Q1 revealed right (2x multiplier), Q2 active and already answered right.
	p.Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 500}
	p.Answers[1] = RoundAnswer{Choice: 1, Correct: true, Points: 2000, ResponseMs: 500}
	p.Answers[2] = RoundAnswer{Text: "cafe", Correct: true, Points: 1100, ResponseMs: 500}
	r.QuestionStatuses[0] = QuestionRevealed
	r.QuestionStatuses[1] = QuestionRevealed
	r.QuestionStatuses[2] = QuestionActive
	r.CompletedOrder = []int{0, 1}
	r.QIndex = 2
	r.Phase = PhaseQuestionActive
	r.recomputePlayerCompletedPoints(p)
	r.recomputeActiveQuestionPoints(p)
	r.recomputeAllStats()

	if p.Answers[1].Points != 2000 || p.Answers[2].Points != 1100 {
		t.Fatalf("unexpected initial points: q1=%d q2=%d", p.Answers[1].Points, p.Answers[2].Points)
	}

	// Non-host, nil Correct, out-of-range, and unrevealed override requests must be ignored.
	tVal := true
	fVal := false
	r.handleInbound(InboundMsg{IsHost: false, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: &tVal}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: nil}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 99, TargetPlayerID: p.ID, Correct: &tVal}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 2, TargetPlayerID: p.ID, Correct: &fVal}, timer)
	if p.Answers[0].Correct || p.Answers[1].Points != 2000 || p.Answers[2].Points != 1100 {
		t.Fatalf("guarded overrides mutated state: q0=%+v q1=%+v q2=%+v", p.Answers[0], p.Answers[1], p.Answers[2])
	}

	// Flip Q0 to true: Q0=1000 (streak 1), Q1=2200 ((1000+100)*2, streak 2), active Q2=1200 (streak 3).
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.PublicID, Correct: &tVal}, timer)
	if !p.Answers[0].Correct || p.Answers[0].Points != 1000 {
		t.Fatalf("Q0 override true: got %+v, want Correct=true Points=1000", p.Answers[0])
	}
	if p.Answers[1].Points != 2200 {
		t.Fatalf("Q1 streak recompute: got %d, want 2200", p.Answers[1].Points)
	}
	if p.Answers[2].Points != 1200 {
		t.Fatalf("active Q2 streak recompute: got %d, want 1200", p.Answers[2].Points)
	}
	if p.Score != 3200 || p.Streak != 2 {
		t.Fatalf("stats after override true: score=%d streak=%d, want 3200/2", p.Score, p.Streak)
	}

	// Flip Q0 back to false: Q1 drops back to 2000 and active Q2 drops back to 1100.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: &fVal}, timer)
	if p.Answers[0].Points != 0 || p.Answers[1].Points != 2000 || p.Answers[2].Points != 1100 {
		t.Fatalf("after override false: q0=%d q1=%d q2=%d", p.Answers[0].Points, p.Answers[1].Points, p.Answers[2].Points)
	}

	// Overriding a revealed practice question keeps its points at 0 and preserves scored streak.
	p.Answers[3] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 400}
	r.QuestionStatuses[3] = QuestionRevealed
	r.CompletedOrder = append(r.CompletedOrder, 3)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 3, TargetPlayerID: p.ID, Correct: &tVal}, timer)
	if !p.Answers[3].Correct || p.Answers[3].Points != 0 || p.Score != 2000 || p.Streak != 1 {
		t.Fatalf("practice override: q3=%+v score=%d streak=%d", p.Answers[3], p.Score, p.Streak)
	}
}

func TestGameHardenR284MergeKickPauseAndExtendEdges(t *testing.T) {
	t.Run("merge online answered src into offline dst triggers reveal", func(t *testing.T) {
		r := NewRoom("R284MG", makeR284Quiz("fixed"))
		timer := time.NewTimer(time.Hour)
		defer stopTimer(timer)

		src := &PlayerState{ID: "src-1", PublicID: "pub-src", Name: "PlayerSrc", Connected: true, Answers: make(map[int]RoundAnswer)}
		dst := &PlayerState{ID: "dst-1", PublicID: "pub-dst", Name: "PlayerDst", Connected: false, Answers: make(map[int]RoundAnswer)}
		other := &PlayerState{ID: "oth-1", PublicID: "pub-oth", Name: "PlayerOth", Connected: true, Answers: make(map[int]RoundAnswer)}
		r.Players[src.ID] = src
		r.Players[dst.ID] = dst
		r.Players[other.ID] = other

		srcConn := &ClientConn{ID: src.ID, SendCh: make(chan []byte, 16)}
		r.addClient(srcConn)

		// Q0 revealed: dst wrong, src right. Q1 active: src and other answered, dst did not.
		r.QuestionStatuses[0] = QuestionRevealed
		r.CompletedOrder = []int{0}
		dst.Answers[0] = RoundAnswer{Choice: 2, Correct: false, Points: 0, ResponseMs: 400}
		src.Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 400}
		src.Answers[1] = RoundAnswer{Choice: 1, Correct: true, Points: 2200, ResponseMs: 400}
		other.Answers[1] = RoundAnswer{Choice: 0, Correct: false, Points: 0, ResponseMs: 400}
		r.QuestionStatuses[1] = QuestionActive
		r.QIndex = 1
		r.Phase = PhaseQuestionActive
		r.QStart = time.Now().UTC().Add(-time.Second)
		r.QDeadline = r.QStart.Add(30 * time.Second)

		// Merge src into dst: dst gains Q0+Q1 correct answers, src gets KICKED(merged), room reveals Q1.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: src.PublicID, TargetPlayerID: dst.PublicID}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("phase after merge = %s, want %s", r.Phase, PhaseQuestionReveal)
		}
		if _, exists := r.Players[src.ID]; exists {
			t.Fatal("source player should be removed after merge")
		}
		if _, kicked := r.kickedIDs[src.ID]; !kicked {
			t.Fatal("source player should be recorded in kickedIDs")
		}
		if dst.Score != 3200 || dst.Streak != 2 {
			t.Fatalf("dst score/streak after merge = %d/%d, want 3200/2", dst.Score, dst.Streak)
		}

		frames := drainR284Frames(srcConn.SendCh)
		if len(frames) == 0 {
			t.Fatal("expected KICKED frame sent to merged source connection")
		}
		var kickedMsg struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(frames[0], &kickedMsg); err != nil {
			t.Fatalf("unmarshal kicked frame: %v", err)
		}
		if kickedMsg.Type != "KICKED" || kickedMsg.Reason != "merged" {
			t.Fatalf("kicked frame = %+v, want KICKED/merged", kickedMsg)
		}
	})

	t.Run("kick while paused defers reveal until resume", func(t *testing.T) {
		r := NewRoom("R284KK", makeR284Quiz("fixed"))
		timer := time.NewTimer(time.Hour)
		defer stopTimer(timer)

		p1 := &PlayerState{ID: "p1", PublicID: "pub1", Name: "PlayerOne", Connected: true, Answers: map[int]RoundAnswer{0: {Choice: 0, Correct: true}}}
		p2 := &PlayerState{ID: "p2", PublicID: "pub2", Name: "PlayerTwo", Connected: true, Answers: make(map[int]RoundAnswer)}
		r.Players[p1.ID] = p1
		r.Players[p2.ID] = p2
		p2Conn := &ClientConn{ID: p2.ID, SendCh: make(chan []byte, 8)}
		r.addClient(p2Conn)

		r.Phase = PhaseQuestionActive
		r.QIndex = 0
		r.QuestionStatuses[0] = QuestionActive
		r.QStart = time.Now().UTC().Add(-2 * time.Second)
		r.QDeadline = r.QStart.Add(30 * time.Second)

		// Pause first.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		if !r.Paused {
			t.Fatal("expected room to be paused")
		}
		// Kicking last unanswered player while paused must NOT reveal prematurely.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p2.PublicID}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("phase after paused kick = %s, want QUESTION_ACTIVE", r.Phase)
		}
		// Resuming sees allConnectedAnswered() == true and reveals immediately.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("phase after unpause = %s, want QUESTION_REVEAL", r.Phase)
		}
	})

	t.Run("extend timer clamps across reading paused and active states", func(t *testing.T) {
		r := NewRoom("R284EX", makeR284Quiz("fixed"))
		timer := time.NewTimer(time.Hour)
		defer stopTimer(timer)

		r.Phase = PhaseQuestionActive
		r.QIndex = 0
		r.QuestionStatuses[0] = QuestionActive

		// Reading mode clamping.
		r.Reading = true
		r.readingDuration = maxQuestionRemaining - 5*time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 30}, timer)
		if r.readingDuration != maxQuestionRemaining {
			t.Fatalf("readingDuration = %v, want %v", r.readingDuration, maxQuestionRemaining)
		}

		// Invalid Seconds ignored.
		r.readingDuration = 10 * time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: -5}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
		if r.readingDuration != 10*time.Second {
			t.Fatalf("invalid extend mutated readingDuration to %v", r.readingDuration)
		}

		// Paused mode clamping.
		r.Reading = false
		r.Paused = true
		r.pausedRemaining = maxQuestionRemaining - 2*time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
		if r.pausedRemaining != maxQuestionRemaining {
			t.Fatalf("pausedRemaining = %v, want %v", r.pausedRemaining, maxQuestionRemaining)
		}

		// Active mode with past deadline rebases from now and clamps at maxQuestionRemaining.
		r.Paused = false
		r.QDeadline = time.Now().UTC().Add(-5 * time.Second)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
		rem := time.Until(r.QDeadline)
		if rem < 295*time.Second || rem > maxQuestionRemaining+time.Second {
			t.Fatalf("active rebased remaining = %v, want ~300s", rem)
		}
	})
}

func TestGameHardenR284OpenAnswerUnicodeModelAndWebhookEdges(t *testing.T) {
	// Numeric tolerance edge cases: NaN, Inf, negative tolerance clamped to 0, Unicode minus, EU decimal.
	for _, tc := range []struct {
		name string
		tol  float64
		ans  []string
		in   string
		want bool
	}{
		{"nan_tol_exact", math.NaN(), []string{"-42,5"}, "\u221242.5", true},
		{"nan_tol_off", math.NaN(), []string{"42"}, "42.1", false},
		{"pos_inf_tol_clamped", math.Inf(1), []string{"10"}, "10.01", false},
		{"neg_inf_tol_clamped", math.Inf(-1), []string{"10"}, "10.01", false},
		{"neg_tol_clamped", -5, []string{"10"}, "10.5", false},
		{"eps_match", 0, []string{"1.0"}, "1.0000000005", true},
		{"bad_target_skipped", 0, []string{"not-a-num", "7"}, "7", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: tc.ans, Tolerance: tc.tol}
			if got := IsOpenAnswerCorrect(q, tc.in); got != tc.want {
				t.Fatalf("IsOpenAnswerCorrect(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}

	// Text normalization: ligatures, NFD combining diacritics, format chars, wildcard.
	if !IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"oeuvre"}}, "œu\u200bvre") {
		t.Fatal("expected ligature + ZWSP to match oeuvre")
	}
	if !IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"aether"}}, "æther") {
		t.Fatal("expected ae ligature match")
	}
	if !IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"strasse"}}, "straße") {
		t.Fatal("expected eszett match")
	}
	if !IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"cafe"}}, "cafe\u0301") {
		t.Fatal("expected NFD combining accent match")
	}
	if IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}}, "\u200b\u202e!!!") {
		t.Fatal("expected punctuation/format-only input to fail even with wildcard")
	}
	if !IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}}, "alpha") {
		t.Fatal("expected wildcard to accept non-empty normalized text")
	}

	// Scoring and multiplier edge cases.
	if got := CalculateScore("speed", -5*time.Second, 20*time.Second, 6); got != 1500 {
		t.Fatalf("negative elapsed speed streak 6 = %d, want 1500", got)
	}
	if got := CalculateScore("speed", -5*time.Second, 20*time.Second, 9); got != 1500 {
		t.Fatalf("streak bonus cap at 6: got %d, want 1500", got)
	}
	if got := CalculateScore("speed", 50*time.Second, 20*time.Second, 1); got != 500 {
		t.Fatalf("late answer speed floor = %d, want 500", got)
	}
	if got := CalculateScore("standard", 50*time.Second, 20*time.Second, 2); got != 1100 {
		t.Fatalf("standard mode streak 2 = %d, want 1100", got)
	}
	for _, mult := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2, 1, 1e12} {
		if got := applyPointsMultiplier(1000, mult); got != 1000 {
			t.Errorf("applyPointsMultiplier(1000, %v) = %d, want 1000", mult, got)
		}
	}

	// Webhook edge cases: empty URL, nil client, nil response, non-2xx, redacted payload.
	r := NewRoom("R284WH", makeR284Quiz("fixed"))
	standings := []PlayerState{{ID: "secret-internal-id", PublicID: "pub-1", Name: "PlayerOne", Score: 1200, Streak: 2}}
	r.postWebhookSummary("   ", "R284WH", "Title", standings)
	r.postWebhookSummaryWithClient(nil, "https://example.invalid/hook", "R284WH", "Title", standings)
	r.postWebhookSummaryWithClient(&http.Client{}, "   ", "R284WH", "Title", standings)

	var seenBody string
	var calls atomic.Int32
	client := &http.Client{
		Transport: r284RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			n := calls.Add(1)
			raw, _ := io.ReadAll(req.Body)
			seenBody = string(raw)
			if n == 2 {
				return nil, nil
			}
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("unavailable")),
				Header:     make(http.Header),
			}, nil
		}),
	}
	r.postWebhookSummaryWithClient(client, "https://example.invalid/hook", "R284WH", "Title", standings)
	r.postWebhookSummaryWithClient(client, "https://example.invalid/hook", "R284WH", "Title", standings)
	if calls.Load() != 2 {
		t.Fatalf("expected 2 webhook calls, got %d", calls.Load())
	}
	if strings.Contains(seenBody, "secret-internal-id") {
		t.Fatalf("webhook payload leaked internal player ID: %s", seenBody)
	}
	if !strings.Contains(seenBody, `"name":"PlayerOne"`) {
		t.Fatalf("webhook payload missing player name: %s", seenBody)
	}
}

func TestGameHardenR284ConcurrentOverrideMergeExtendAndHubRace(t *testing.T) {
	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 4)
	defer h.Close()

	r, err := h.CreateRoom(makeR284Quiz("speed"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ctx := context.Background()
	p1, err := r.JoinPlayer(ctx, "PlayerOne")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := r.JoinPlayer(ctx, "PlayerTwo")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	waitRead := true
	practice := 0
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", WaitForRead: &waitRead, PracticeCount: &practice, Lang: "en"})
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			tVal := id%2 == 0
			for i := range 25 {
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: (i % 5) + 1})
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.ID, Correct: &tVal})
				r.SendInbound(InboundMsg{IsHost: false, PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: i % 3})
				r.SendInbound(InboundMsg{IsHost: false, PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
				_, _ = r.Info(ctx)
				_, _ = h.GetRoom(r.Code)
				_ = h.SweepExpired()
				_ = fmt.Sprintf("%d-%d", id, i)
			}
		}(g)
	}
	wg.Wait()

	// Exercise merge concurrently with reads and shutdown.
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: p2.ID, TargetPlayerID: p1.ID})
	info, err := r.Info(ctx)
	if err != nil {
		t.Fatalf("Room.Info after race stress: %v", err)
	}
	if info.PlayerCount < 1 {
		t.Fatalf("expected at least 1 player remaining, got %d", info.PlayerCount)
	}
}
