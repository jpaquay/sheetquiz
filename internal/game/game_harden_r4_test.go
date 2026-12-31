package game

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func hardenR4Quiz(scoringMode string) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:          "R4 Hardening Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    scoringMode,
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 15},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	}
}

func readAckMsg(t *testing.T, ch <-chan []byte) AnswerAckMsg {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				t.Fatal("client SendCh closed before receiving ANSWER_ACK")
			}
			var base struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &base); err != nil {
				continue
			}
			if base.Type == "ANSWER_ACK" {
				var ack AnswerAckMsg
				if err := json.Unmarshal(raw, &ack); err != nil {
					t.Fatalf("unmarshal ANSWER_ACK: %v", err)
				}
				return ack
			}
		case <-timer.C:
			t.Fatal("timed out waiting for ANSWER_ACK")
		}
	}
}

func TestGameHardenR4QuestionDurationAndMultiplierBounds(t *testing.T) {
	const maxSafeSec = math.MaxInt64 / int64(time.Second)

	durCases := []struct {
		name    string
		timeSec int
		want    time.Duration
	}{
		{"negative_defaults_15s", -10, 15 * time.Second},
		{"zero_defaults_15s", 0, 15 * time.Second},
		{"normal_20s", 20, 20 * time.Second},
		{"max_safe_sec", int(maxSafeSec), time.Duration(maxSafeSec) * time.Second},
		{"overflow_clamped", math.MaxInt, time.Duration(maxSafeSec) * time.Second},
	}
	for _, tc := range durCases {
		t.Run(tc.name, func(t *testing.T) {
			got := questionDuration(tc.timeSec)
			if got != tc.want {
				t.Fatalf("questionDuration(%d) = %v, want %v", tc.timeSec, got, tc.want)
			}
			if got <= 0 {
				t.Fatalf("questionDuration(%d) returned non-positive duration %v", tc.timeSec, got)
			}
		})
	}

	multCases := []struct {
		name string
		pts  int
		mult float64
		want int
	}{
		{"nan_ignored", 1000, math.NaN(), 1000},
		{"pos_inf_ignored", 1000, math.Inf(1), 1000},
		{"neg_inf_ignored", 1000, math.Inf(-1), 1000},
		{"finite_huge_overflow_ignored", 1000, 1e300, 1000},
		{"exceeds_int32_ignored", 1000, 1e7, 1000},
		{"zero_ignored", 1000, 0, 1000},
		{"negative_ignored", 1000, -1.5, 1000},
		{"one_unchanged", 1000, 1, 1000},
		{"valid_double", 1000, 2, 2000},
		{"valid_half", 1000, 0.5, 500},
	}
	for _, tc := range multCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := applyPointsMultiplier(tc.pts, tc.mult); got != tc.want {
				t.Fatalf("applyPointsMultiplier(%d, %v) = %d, want %d", tc.pts, tc.mult, got, tc.want)
			}
		})
	}
}

func TestGameHardenR4HostMergeRecomputesActiveQuestionPoints(t *testing.T) {
	t.Run("merge_extends_streak_and_recomputes_active_points", func(t *testing.T) {
		r := NewRoom("MRG401", hardenR4Quiz("standard"))
		src, err := r.handleJoin("SrcPlayer")
		if err != nil {
			t.Fatalf("join src: %v", err)
		}
		dst, err := r.handleJoin("DstPlayer")
		if err != nil {
			t.Fatalf("join dst: %v", err)
		}

		srcConn := &ClientConn{ID: src.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.addClient(srcConn)

		// Completed Q0 and Q1: dst missed Q0 but got Q1 (streak=1); src got Q0 right.
		r.QuestionStatuses[0] = QuestionRevealed
		r.QuestionStatuses[1] = QuestionRevealed
		r.CompletedOrder = []int{0, 1}
		r.Players[src.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 500}
		r.Players[src.ID].Answers[1] = RoundAnswer{Choice: 0, Correct: false, Points: 0, ResponseMs: 500}
		r.Players[dst.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 500}
		r.Players[dst.ID].Answers[1] = RoundAnswer{Choice: 1, Correct: true, Points: 1000, ResponseMs: 500}

		// Q2 is active and unrevealed; dst answered with pre-merge streak=2 (1100 pts).
		r.Phase = PhaseQuestionActive
		r.QIndex = 2
		r.QuestionStatuses[2] = QuestionActive
		r.Players[dst.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: true, Points: 1100, ResponseMs: 250}

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_MERGE_PLAYER",
			SourcePlayerID: src.ID,
			TargetPlayerID: dst.ID,
		}, timer)

		if _, exists := r.Players[src.ID]; exists {
			t.Fatal("expected source player to be removed after merge")
		}
		if _, kicked := r.kickedIDs[src.ID]; !kicked {
			t.Fatal("expected source player ID in kickedIDs after merge")
		}
		select {
		case raw, ok := <-srcConn.SendCh:
			if !ok {
				t.Fatal("expected KICKED frame before channel close")
			}
			var msg struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("unmarshal kicked frame: %v", err)
			}
			if msg.Type != "KICKED" || msg.Reason != "merged" {
				t.Fatalf("unexpected frame: %+v", msg)
			}
		default:
			t.Fatal("expected KICKED frame enqueued for merged source client")
		}
		if !srcConn.closed.Load() {
			t.Fatal("expected merged source client send channel to be closed")
		}

		// dst now has Q0=correct, Q1=correct (streak=2), so active Q2 must be streak=3 => 1200 pts.
		got := r.Players[dst.ID].Answers[2].Points
		if got != 1200 {
			t.Fatalf("active Q2 points after merge = %d, want 1200", got)
		}
		// Verify completed Q0/Q1 points also recomputed with streak 1 & 2.
		if p0, p1 := r.Players[dst.ID].Answers[0].Points, r.Players[dst.ID].Answers[1].Points; p0 != 1000 || p1 != 1100 {
			t.Fatalf("completed Q0/Q1 points = (%d, %d), want (1000, 1100)", p0, p1)
		}
	})

	t.Run("merge_zeros_stale_points_on_incorrect_or_practice_active", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			practice bool
			correct  bool
		}{
			{"incorrect_active_stale_points", false, false},
			{"practice_active_stale_points", true, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				quiz := hardenR4Quiz("standard")
				quiz.Questions[2].Practice = tc.practice
				r := NewRoom("MRG402", quiz)
				src, _ := r.handleJoin("Src")
				dst, _ := r.handleJoin("Dst")
				r.Phase = PhaseQuestionActive
				r.QIndex = 2
				r.QuestionStatuses[2] = QuestionActive
				r.Players[src.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: tc.correct, Points: 9999, ResponseMs: 100}

				timer := time.NewTimer(time.Hour)
				defer timer.Stop()
				r.handleInbound(InboundMsg{
					IsHost:         true,
					Type:           "HOST_MERGE_PLAYER",
					SourcePlayerID: src.ID,
					TargetPlayerID: dst.ID,
				}, timer)

				if got := r.Players[dst.ID].Answers[2].Points; got != 0 {
					t.Fatalf("expected 0 points for %s, got %d", tc.name, got)
				}
			})
		}
	})
}

func TestGameHardenR4MalformedMessagesAndBounds(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Bounds Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "Q1", AcceptedAnswers: []string{"paris"}, CorrectAnswer: "Paris", TimeSec: 15},
		},
	}
	r := NewRoom("BND401", quiz)
	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	pConn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	r.addClient(pConn)

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	// Non-host cannot execute host commands.
	for _, cmd := range []string{"HOST_NEXT", "HOST_GOTO", "HOST_REOPEN", "HOST_KICK", "HOST_LOCK", "HOST_PAUSE", "HOST_PHASE", "HOST_MERGE_PLAYER", "HOST_OVERRIDE_ANSWER", "HOST_EXTEND_TIMER", "HOST_START_TIMER", "HOST_CONFIG"} {
		r.handleInbound(InboundMsg{IsHost: false, PlayerID: p.ID, Type: cmd, QuestionIndex: 0, TargetPlayerID: p.ID, Phase: PhasePodium, Seconds: 10}, timer)
	}
	if r.Phase != PhaseLobby || r.Locked || len(r.Players) != 1 {
		t.Fatalf("non-host altered room state: phase=%s locked=%v players=%d", r.Phase, r.Locked, len(r.Players))
	}

	// Host sending PLAYER_ANSWER and unknown player sending PLAYER_ANSWER are ignored.
	r.handleInbound(InboundMsg{IsHost: true, PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: "nonexistent", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)

	// Answer during LOBBY rejected.
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "round_not_active" {
		t.Fatalf("lobby ack = %+v, want round_not_active", ack)
	}

	// Start Q0 in reading mode.
	wfr := true
	_ = r.applyRoomConfig(&wfr, nil, "")
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)

	// Mismatched ExpectedQuestionIndex does not end reading.
	wrongIdx := 99
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx}, timer)
	if !r.Reading {
		t.Fatal("expected reading mode to remain active on mismatched ExpectedQuestionIndex")
	}

	// Answer during reading rejected.
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "reading" {
		t.Fatalf("reading ack = %+v, want reading", ack)
	}

	// Extend timer out-of-bounds ignored; valid extend capped at maxQuestionRemaining.
	beforeDur := r.readingDuration
	for _, badSec := range []int{0, -1, 301, math.MaxInt} {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: badSec}, timer)
	}
	if r.readingDuration != beforeDur {
		t.Fatalf("invalid extend changed readingDuration from %v to %v", beforeDur, r.readingDuration)
	}
	for range 5 {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	}
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("readingDuration = %v, want capped at %v", r.readingDuration, maxQuestionRemaining)
	}

	// Begin timer with matching ExpectedQuestionIndex.
	rightIdx := 0
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx}, timer)
	if r.Reading {
		t.Fatal("expected reading mode to end on matching ExpectedQuestionIndex")
	}

	// Pause and check paused answer rejection.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "paused" {
		t.Fatalf("paused ack = %+v, want paused", ack)
	}
	// Resume.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)

	// Wrong question index & invalid MCQ choices.
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
	if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "wrong_question" {
		t.Fatalf("wrong_question ack = %+v", ack)
	}
	for _, badChoice := range []int{-1, 2, 100} {
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: badChoice}, timer)
		if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "invalid_choice" {
			t.Fatalf("bad choice %d ack = %+v, want invalid_choice", badChoice, ack)
		}
	}

	// Out-of-bounds HOST_GOTO / HOST_REOPEN / HOST_OVERRIDE_ANSWER are safe no-ops.
	correctTrue := true
	for _, badIdx := range []int{-1, len(quiz.Questions), 999} {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: badIdx}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: badIdx}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: badIdx, TargetPlayerID: p.ID, Correct: &correctTrue}, timer)
	}
	// HOST_OVERRIDE_ANSWER with nil Correct or unrevealed question is safe no-op.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: nil}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p.ID, Correct: &correctTrue}, timer)

	// Jump to Q1 (text question) and test empty/control-only answer rejection.
	wfrFalse := false
	_ = r.applyRoomConfig(&wfrFalse, nil, "")
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	for _, emptyTxt := range []string{"", "   \t\r\n  ", "\x00\x07\u200b\u202e"} {
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: emptyTxt}, timer)
		if ack := readAckMsg(t, pConn.SendCh); ack.Accepted || ack.Reason != "empty_answer" {
			t.Fatalf("empty text %q ack = %+v, want empty_answer", emptyTxt, ack)
		}
	}

	// Empty-question quiz stays in LOBBY on HOST_NEXT.
	emptyRoom := NewRoom("EMP401", &sheets.QuizSpec{Title: "Empty"})
	emptyRoom.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if emptyRoom.Phase != PhaseLobby {
		t.Fatalf("empty quiz phase = %s, want LOBBY", emptyRoom.Phase)
	}
}

type mockRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mockRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestGameHardenR4PostWebhookSummaryNilClientAndOfflineMock(t *testing.T) {
	r := NewRoom("WHK401", hardenR4Quiz("standard"))
	standings := []PlayerState{
		{ID: "secret-internal-id", PublicID: "p1", Name: "Alice", Score: 2100, Streak: 2},
	}

	// Nil client must not panic.
	r.postWebhookSummaryWithClient(nil, "https://webhook.example.test/summary", r.Code, r.Quiz.Title, standings)

	// Valid offline mock verifies redaction of internal ID.
	var capturedBody []byte
	var called atomic.Int32
	okClient := &http.Client{
		Transport: mockRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			called.Add(1)
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			capturedBody = body
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Body:       io.NopCloser(bytes.NewReader(nil)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	r.postWebhookSummaryWithClient(okClient, "https://webhook.example.test/summary", r.Code, r.Quiz.Title, standings)
	if called.Load() != 1 {
		t.Fatalf("expected 1 mock webhook call, got %d", called.Load())
	}
	if strings.Contains(string(capturedBody), "secret-internal-id") {
		t.Fatalf("webhook payload leaked internal player ID: %s", capturedBody)
	}
	var payload struct {
		RoomCode  string            `json:"room_code"`
		Standings []WebhookStanding `json:"standings"`
	}
	if err := json.Unmarshal(capturedBody, &payload); err != nil {
		t.Fatalf("unmarshal webhook payload: %v", err)
	}
	if payload.RoomCode != "WHK401" || len(payload.Standings) != 1 || payload.Standings[0].Rank != 1 || payload.Standings[0].Score != 2100 {
		t.Fatalf("unexpected webhook payload: %+v", payload)
	}

	// Non-2xx and transport error paths do not panic.
	errClient := &http.Client{
		Transport: mockRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline transport failure")
		}),
	}
	r.postWebhookSummaryWithClient(errClient, "https://webhook.example.test/summary", r.Code, r.Quiz.Title, standings)

	badStatusClient := &http.Client{
		Transport: mockRoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader("upstream error")),
				Header:     make(http.Header),
			}, nil
		}),
	}
	r.postWebhookSummaryWithClient(badStatusClient, "https://webhook.example.test/summary", r.Code, r.Quiz.Title, standings)
}

func TestGameHardenR4HubAndRoomCancellationRace(t *testing.T) {
	// Nil receivers / arguments safety.
	var nilConn *ClientConn
	if nilConn.Enqueue([]byte("x")) || nilConn.DroppedFrames() != 0 {
		t.Fatal("nil ClientConn methods should safely no-op")
	}
	nilConn.closeSend()

	// Pre-cancelled room exits cleanly and RPCs return ErrRoomClosed.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	r := NewRoom("CNL401", hardenR4Quiz("standard"))
	if r.Register(nil) || r.Unregister(nil) {
		t.Fatal("Register/Unregister(nil) must return false")
	}
	r.Start(cancelledCtx)
	<-r.Done()

	if _, err := r.JoinPlayer(context.Background(), "Late"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("JoinPlayer on closed room = %v, want ErrRoomClosed", err)
	}
	if _, err := r.Info(context.Background()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Info on closed room = %v, want ErrRoomClosed", err)
	}
	if _, err := r.Standings(context.Background()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Standings on closed room = %v, want ErrRoomClosed", err)
	}
	if _, err := r.QuestionSnapshot(context.Background(), 0); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("QuestionSnapshot on closed room = %v, want ErrRoomClosed", err)
	}

	// Hub validation and error paths.
	hub := NewHubWithMaxRooms(0, 0, 2)
	if _, err := hub.CreateRoom(nil); err == nil {
		t.Fatal("expected error creating room with nil quiz")
	}

	hub.mu.Lock()
	hub.codeGen = func(int) (string, error) { return "", errors.New("rng failure") }
	hub.mu.Unlock()
	if _, err := hub.CreateRoom(hardenR4Quiz("standard")); err == nil {
		t.Fatal("expected codeGen error")
	}

	hub.mu.Lock()
	hub.codeGen = func(int) (string, error) { return "BAD!00", nil }
	hub.mu.Unlock()
	if _, err := hub.CreateRoom(hardenR4Quiz("standard")); err == nil {
		t.Fatal("expected invalid generated code error")
	}

	hub.mu.Lock()
	hub.codeGen = func(int) (string, error) { return "ABC234", nil }
	hub.mu.Unlock()
	room, err := hub.CreateRoom(hardenR4Quiz("standard"))
	if err != nil {
		t.Fatalf("CreateRoom valid: %v", err)
	}
	if _, err := hub.CreateRoom(hardenR4Quiz("standard")); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Fatalf("CreateRoom collision exhaustion = %v, want ErrRoomCodeExhausted", err)
	}

	// Concurrent malformed lookups and sweeps under -race.
	var wg sync.WaitGroup
	badCodes := []string{"", "   ", "AB/CD!", strings.Repeat("A", maxLookupRoomCodeLen+1), "ABC\n234", "abc$12"}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, ok := hub.GetRoom(badCodes[(id+j)%len(badCodes)]); ok {
					t.Errorf("unexpected hit for malformed code")
				}
				_, _ = hub.GetRoom(" " + strings.ToLower(room.Code) + " ")
				_ = hub.SweepExpired()
			}
		}(i)
	}
	wg.Wait()

	// Closing hub rejects subsequent CreateRoom and double Close is safe.
	hub.Close()
	hub.Close()
	if _, err := hub.CreateRoom(hardenR4Quiz("standard")); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("CreateRoom after Close = %v, want ErrRoomClosed", err)
	}
}
