package game

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r249QuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r249",
		Title:          "Room Harden R249 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:            0,
				Type:             sheets.QuestionTypeMCQ,
				Prompt:           "Q0 prompt",
				Options:          []string{"OptA", "OptB", "OptC"},
				CorrectIndex:     1,
				TimeSec:          20,
				PointsMultiplier: 1.5,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Q1 open",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"delta"},
				CorrectAnswer:   "delta",
				TimeSec:         25,
			},
			{
				Index:        2,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q2 practice",
				Options:      []string{"Yes", "No"},
				CorrectIndex: 0,
				TimeSec:      15,
				Practice:     true,
			},
		},
	}
}

func r249NewClient(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

func r249Drain(ch <-chan []byte) [][]byte {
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

func TestRoomHardenR249PreStartAndShutdownChannelBackpressure(t *testing.T) {
	// Pre-start full lifecycleCh and hostInboundCh return false without blocking.
	r := NewRoom("RM249A", r249QuizSpec())
	if r.Register(nil) {
		t.Fatal("expected Register(nil) to return false")
	}
	if r.Unregister(nil) {
		t.Fatal("expected Unregister(nil) to return false")
	}
	for range cap(r.lifecycleCh) {
		if !r.Register(r249NewClient("p-fill", false, 1)) {
			t.Fatal("expected lifecycleCh fill to succeed before full")
		}
	}
	if r.Register(r249NewClient("p-overflow", false, 1)) {
		t.Fatal("expected Register to return false when pre-start lifecycleCh is full")
	}

	for range cap(r.hostInboundCh) {
		if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
			t.Fatal("expected hostInboundCh fill to succeed before full")
		}
	}
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected SendInbound(host) to return false when pre-start hostInboundCh is full")
	}

	// Started room: pre-fill hostInboundCh while actor is not yet running, then close doneCh to unblock SendInbound.
	r2 := NewRoom("RM249B", r249QuizSpec())
	r2.started.Store(true)
	for range cap(r2.hostInboundCh) {
		r2.hostInboundCh <- InboundMsg{IsHost: true, Type: "HOST_LOCK"}
	}
	resCh := make(chan bool, 1)
	go func() {
		resCh <- r2.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
	}()
	time.Sleep(10 * time.Millisecond)
	close(r2.doneCh)
	select {
	case got := <-resCh:
		if got {
			t.Fatal("expected SendInbound(host) to return false when doneCh closes while blocked")
		}
	case <-time.After(time.Second):
		t.Fatal("SendInbound(host) did not unblock after doneCh closed")
	}
}

func TestRoomHardenR249HostNextAllRevealedHostConfigAndOverrideNoAnswer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	r := NewRoom("RM249C", r249QuizSpec())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p, err := r.handleJoin("UnitOne")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	pConn := r249NewClient(p.ID, false, 16)
	hostConn := r249NewClient("host-249", true, 16)
	r.handleRegister(pConn)
	r.handleRegister(hostConn)
	r249Drain(pConn.SendCh)
	r249Drain(hostConn.SendCh)

	// Mark all questions revealed while in LOBBY; HOST_NEXT must jump to Q0 QUESTION_REVEAL.
	for i := range r.QuestionStatuses {
		r.QuestionStatuses[i] = QuestionRevealed
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionReveal || r.QIndex != 0 {
		t.Fatalf("expected Q0 QUESTION_REVEAL, got phase=%s q=%d", r.Phase, r.QIndex)
	}

	// HOST_OVERRIDE_ANSWER for a player with NO answer on Q0 must be a no-op.
	tr := true
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: p.PublicID,
		Correct:        &tr,
	}, timer)
	if len(r.Players[p.ID].Answers) != 0 || r.Players[p.ID].Score != 0 {
		t.Fatalf("expected override on missing answer to be no-op, got answers=%d score=%d",
			len(r.Players[p.ID].Answers), r.Players[p.ID].Score)
	}

	// HOST_NEXT from QUESTION_REVEAL on practice Q2 with no unrevealed questions jumps directly to PODIUM.
	r.QIndex = 2
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhasePodium {
		t.Fatalf("expected direct transition to PODIUM after practice reveal, got %s", r.Phase)
	}

	// Verify HOST_CONFIG on a started room updates WaitForRead and broadcasts STATE_SYNC.
	rLive := NewRoom("RM249D", r249QuizSpec())
	rLive.Start(ctx)
	defer rLive.Stop()
	hLive := r249NewClient("host-live", true, 16)
	if !rLive.Register(hLive) {
		t.Fatal("register host failed")
	}
	wfr := true
	if !rLive.SendInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", WaitForRead: &wfr}) {
		t.Fatal("send HOST_CONFIG failed")
	}
	deadline := time.Now().Add(2 * time.Second)
	var sawWaitForRead bool
	for time.Now().Before(deadline) && !sawWaitForRead {
		select {
		case frame := <-hLive.SendCh:
			var msg StateSyncMsg
			if json.Unmarshal(frame, &msg) == nil && msg.Type == "STATE_SYNC" && msg.WaitForRead {
				sawWaitForRead = true
			}
		case <-time.After(20 * time.Millisecond):
		}
	}
	if !sawWaitForRead {
		t.Fatal("expected STATE_SYNC with WaitForRead=true after HOST_CONFIG on started room")
	}
}

func TestRoomHardenR249RecomputeActiveReleaseIdleExtendAndBroadcastJSONEviction(t *testing.T) {
	// questionDuration overflow & default bounds.
	if got := questionDuration(0); got != 15*time.Second {
		t.Fatalf("questionDuration(0) = %v, want 15s", got)
	}
	if got := questionDuration(-10); got != 15*time.Second {
		t.Fatalf("questionDuration(-10) = %v, want 15s", got)
	}
	const maxSafeTimeSec = math.MaxInt64 / int64(time.Second)
	if got := questionDuration(math.MaxInt); got != time.Duration(maxSafeTimeSec)*time.Second {
		t.Fatalf("questionDuration(MaxInt) = %v, want clamped max", got)
	}

	r := NewRoom("RM249E", r249QuizSpec())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p1, _ := r.handleJoin("UnitAlpha")
	p2, _ := r.handleJoin("UnitBeta")
	c1 := r249NewClient(p1.ID, false, 8)
	c2 := r249NewClient(p2.ID, false, 16)
	r.handleRegister(c1)
	r.handleRegister(c2)
	r249Drain(c1.SendCh)
	r249Drain(c2.SendCh)

	// releaseIdleActiveQuestion leaves status intact if status != QuestionActive.
	r.Phase = PhaseQuestionActive
	r.QIndex = 0
	r.QuestionStatuses[0] = QuestionRevealed
	r.releaseIdleActiveQuestion()
	if r.QuestionStatuses[0] != QuestionRevealed {
		t.Fatalf("expected non-active status preserved, got %s", r.QuestionStatuses[0])
	}

	// Set up active unrevealed Q0 and exercise recomputeActiveQuestionPoints branches.
	r.QuestionStatuses[0] = QuestionActive
	// No answer branch (no-op).
	r.recomputeActiveQuestionPoints(r.Players[p1.ID])

	// Negative ResponseMs clamped to 0 and multiplier 1.5 applied.
	r.Players[p1.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: true, ResponseMs: -250}
	r.recomputeActiveQuestionPoints(r.Players[p1.ID])
	if got := r.Players[p1.ID].Answers[0].Points; got != 1500 {
		t.Fatalf("expected negative elapsed clamped to 0 with 1.5x => 1500, got %d", got)
	}

	// Wrong active answer resets Points to 0.
	r.Players[p1.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: false, Points: 999}
	r.recomputeActiveQuestionPoints(r.Players[p1.ID])
	if got := r.Players[p1.ID].Answers[0].Points; got != 0 {
		t.Fatalf("expected wrong active answer points=0, got %d", got)
	}

	// Practice active correct answer resets Points to 0.
	r.QIndex = 2
	r.QuestionStatuses[2] = QuestionActive
	r.Players[p1.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: true, Points: 500}
	r.recomputeActiveQuestionPoints(r.Players[p1.ID])
	if got := r.Players[p1.ID].Answers[2].Points; got != 0 {
		t.Fatalf("expected practice active answer points=0, got %d", got)
	}

	// HOST_EXTEND_TIMER bounds: non-host, 0, -1, 301 ignored; 300 accepted and rebases past deadline.
	r.QIndex = 0
	r.QuestionStatuses[0] = QuestionActive
	pastDeadline := time.Now().UTC().Add(-5 * time.Second)
	r.QDeadline = pastDeadline
	r.handleInbound(InboundMsg{IsHost: false, Type: "HOST_EXTEND_TIMER", Seconds: 30}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: -5}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
	if !r.QDeadline.Equal(pastDeadline) {
		t.Fatal("expected invalid HOST_EXTEND_TIMER commands to leave deadline unchanged")
	}
	beforeExtend := time.Now().UTC()
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	if r.QDeadline.Before(beforeExtend.Add(290 * time.Second)) {
		t.Fatalf("expected past deadline rebased +300s, got %v", r.QDeadline)
	}

	// broadcastJSON evicts slow client c1; since remaining connected c2 already answered Q0, room reveals!
	if !r.Players[p1.ID].Connected || !r.Players[p2.ID].Connected {
		t.Fatalf("expected both players connected before broadcastJSON, p1=%v p2=%v",
			r.Players[p1.ID].Connected, r.Players[p2.ID].Connected)
	}
	r.Players[p2.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: true, Points: 1000}
	r249Drain(c1.SendCh)
	r249Drain(c2.SendCh)
	for range cap(c1.SendCh) {
		if !c1.Enqueue([]byte("{}")) {
			t.Fatal("failed to fill c1 send buffer")
		}
	}
	r.broadcastJSON(map[string]string{"type": "PING"})
	if r.Players[p1.ID].Connected {
		t.Fatal("expected slow player c1 disconnected by broadcastJSON")
	}
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after broadcastJSON evicted last unanswered player, got %s", r.Phase)
	}
}

func TestRoomHardenR249AllocatePlayerIDCookieAndAnswerRejections(t *testing.T) {
	r := NewRoom("RM249F", r249QuizSpec())
	r.Players["taken-id"] = &PlayerState{
		ID: "taken-id", PublicID: "p1", Name: "Taken", Answers: map[int]RoundAnswer{},
	}
	r.kickedIDs["kicked-id"] = struct{}{}

	// Skips empty, taken, and kicked IDs then succeeds.
	seq := []string{"   ", "taken-id", "kicked-id", "fresh-id-249"}
	idx := 0
	r.playerIDGen = func() (string, error) {
		v := seq[idx]
		idx++
		return v, nil
	}
	gotID, err := r.allocatePlayerID()
	if err != nil || gotID != "fresh-id-249" {
		t.Fatalf("allocatePlayerID = (%q, %v), want (fresh-id-249, nil)", gotID, err)
	}

	// Propagates generator error immediately.
	genErr := errors.New("entropy unavailable")
	r.playerIDGen = func() (string, error) { return "", genErr }
	if _, err := r.allocatePlayerID(); !errors.Is(err, genErr) {
		t.Fatalf("expected generator error %v, got %v", genErr, err)
	}

	// Exhausts after MaxPlayerIDRetries collisions.
	attempts := 0
	r.playerIDGen = func() (string, error) {
		attempts++
		return "taken-id", nil
	}
	if _, err := r.allocatePlayerID(); !errors.Is(err, ErrPlayerIDExhausted) {
		t.Fatalf("expected ErrPlayerIDExhausted, got %v", err)
	}
	if attempts != MaxPlayerIDRetries {
		t.Fatalf("expected %d attempts, got %d", MaxPlayerIDRetries, attempts)
	}

	// Kicked cookie with empty name returns ErrEmptyNickname.
	if _, _, err := r.handleJoinWithCookie("   ", "kicked-id"); !errors.Is(err, ErrEmptyNickname) {
		t.Fatalf("expected ErrEmptyNickname for kicked cookie + blank name, got %v", err)
	}

	// Locked room: valid cookie with punctuation-only name does not match alphanumeric name.
	r.Locked = true
	if _, _, err := r.handleJoinWithCookie("!!!", "taken-id"); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for punctuation-only mismatch, got %v", err)
	}

	// Verify all PLAYER_ANSWER rejection reasons via ACK frames.
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)
	c := r249NewClient("taken-id", false, 16)
	r.handleRegister(c)
	r249Drain(c.SendCh)

	expectReason := func(msg InboundMsg, want string) {
		t.Helper()
		r.handleInbound(msg, timer)
		frames := r249Drain(c.SendCh)
		if len(frames) == 0 {
			t.Fatalf("expected ANSWER_ACK(%s), got no frames", want)
		}
		var ack AnswerAckMsg
		if err := json.Unmarshal(frames[len(frames)-1], &ack); err != nil {
			t.Fatalf("unmarshal ack: %v", err)
		}
		if ack.Accepted || ack.Reason != want {
			t.Fatalf("got accepted=%v reason=%q, want false %q", ack.Accepted, ack.Reason, want)
		}
	}

	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, "round_not_active")

	r.Phase = PhaseQuestionActive
	r.QIndex = 0
	r.QuestionStatuses[0] = QuestionActive
	r.Reading = true
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, "wrong_question")
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, "reading")

	r.Reading = false
	r.Paused = true
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, "paused")

	r.Paused = false
	r.QDeadline = time.Now().UTC().Add(-time.Second)
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, "deadline_passed")

	r.QDeadline = time.Now().UTC().Add(20 * time.Second)
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 99}, "invalid_choice")

	// Open text question rejects invisible-only input with empty_answer.
	r.QIndex = 1
	r.QuestionStatuses[1] = QuestionActive
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "\u200b\u200c\x07"}, "empty_answer")

	// Already answered rejection.
	r.Players["taken-id"].Answers[1] = RoundAnswer{Text: "delta", Correct: true}
	expectReason(InboundMsg{PlayerID: "taken-id", Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "delta"}, "already_answered")

	// Webhook offline helper edge cases: blank URL and control character in URL.
	r.postWebhookSummary("   ", "RM249F", "Title", nil)
	r.postWebhookSummaryWithClient(&http.Client{}, "https://example.invalid/\x7fbad", "RM249F", "Title", r.sortedLeaderboard())
}

func TestRoomHardenR249ConcurrentOverrideExtendAndStandingsRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	r := NewRoom("RM249G", r249QuizSpec())
	r.Start(ctx)
	host := r249NewClient("host-r249", true, 64)
	r.Register(host)
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := r.JoinPlayer(ctx, "Squad"+string(rune('A'+idx%10)))
			if err != nil {
				return
			}
			c := r249NewClient(p.ID, false, 8)
			r.Register(c)
			_ = r.SendInbound(InboundMsg{
				PlayerID:      p.ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        idx % 3,
			})
			_, _ = r.Standings(ctx)
			_, _ = r.Info(ctx)
			_, _ = r.QuestionSnapshot(ctx, idx%3)
			r.Unregister(c)
		}(i)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		tr := true
		for i := range 10 {
			_ = r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			wfr := i%2 == 0
			_ = r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", WaitForRead: &wfr})
			_ = r.SendInbound(InboundMsg{
				IsHost:         true,
				Type:           "HOST_OVERRIDE_ANSWER",
				QuestionIndex:  0,
				TargetPlayerID: "p1",
				Correct:        &tr,
			})
		}
	}()
	wg.Wait()
	r.Stop()

	if strings.TrimSpace(r.Code) != "RM249G" {
		t.Fatalf("unexpected room code %q", r.Code)
	}
}
