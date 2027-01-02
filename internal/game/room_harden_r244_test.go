package game

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r244QuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r244",
		Title:          "Room Harden R244 Quiz",
		Lang:           "en",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 30},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 30},
			{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "Q2", Options: []string{"A", "B", "C"}, CorrectIndex: 2, TimeSec: 30},
			{Index: 3, Type: sheets.QuestionTypeMCQ, Prompt: "Q3", Options: []string{"A", "B", "C"}, CorrectIndex: 0, TimeSec: 30},
			{Index: 4, Type: sheets.QuestionTypeMCQ, Prompt: "QP", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15, Practice: true},
		},
	}
}

func r244NewClient(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

func r244DrainFrames(ch <-chan []byte) [][]byte {
	var out [][]byte
	for {
		select {
		case frame, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, frame)
		default:
			return out
		}
	}
}

type r244RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r244RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRoomHardenR244ReverseOrderOverrideAndMergeRecompute(t *testing.T) {
	room := NewRoom("RM244A", r244QuizSpec())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	src, err := room.handleJoin("PlayerSrc")
	if err != nil {
		t.Fatalf("join src: %v", err)
	}
	dst, err := room.handleJoin("PlayerDst")
	if err != nil {
		t.Fatalf("join dst: %v", err)
	}

	srcConn := r244NewClient(src.ID, false, 8)
	dstConn := r244NewClient(dst.ID, false, 8)
	room.handleRegister(srcConn)
	room.handleRegister(dstConn)

	// Reveal questions in reverse order: 2 -> 1 -> 0.
	room.CompletedOrder = []int{2, 1, 0}
	room.QuestionStatuses[2] = QuestionRevealed
	room.QuestionStatuses[1] = QuestionRevealed
	room.QuestionStatuses[0] = QuestionRevealed

	// dst: Q2 correct, Q1 wrong, Q0 wrong.
	// src: Q1 correct (should overwrite dst's wrong answer on merge).
	room.Players[dst.ID].Answers[2] = RoundAnswer{Choice: 2, Correct: true, Points: 1000, ResponseMs: 100}
	room.Players[dst.ID].Answers[1] = RoundAnswer{Choice: 0, Correct: false, Points: 0, ResponseMs: 200}
	room.Players[dst.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 300}
	room.Players[src.ID].Answers[1] = RoundAnswer{Choice: 1, Correct: true, Points: 1000, ResponseMs: 150}

	// Start active Q3 and submit a correct answer for dst before merge.
	room.Phase = PhaseQuestionActive
	room.QIndex = 3
	room.QuestionStatuses[3] = QuestionActive
	room.QStart = time.Now().UTC().Add(-time.Second)
	room.QDeadline = time.Now().UTC().Add(20 * time.Second)
	room.Players[dst.ID].Answers[3] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 1000}

	// Merge src into dst.
	room.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: src.PublicID,
		TargetPlayerID: dst.PublicID,
	}, timer)

	// Verify src was removed, kicked, and sent KICKED frame with reason "merged".
	if _, exists := room.Players[src.ID]; exists {
		t.Fatal("expected merged source player to be removed")
	}
	if _, kicked := room.kickedIDs[src.ID]; !kicked {
		t.Fatal("expected merged source player ID in kickedIDs")
	}
	srcFrames := r244DrainFrames(srcConn.SendCh)
	var sawMerged bool
	for _, f := range srcFrames {
		var m struct {
			Type   string `json:"type"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(f, &m) == nil && m.Type == "KICKED" && m.Reason == "merged" {
			sawMerged = true
		}
	}
	if !sawMerged {
		t.Fatalf("expected KICKED(merged) frame for source player, got %d frames", len(srcFrames))
	}

	// Merging triggered reveal on Q3 because dst was the only remaining connected player and had answered.
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected transition to QUESTION_REVEAL after merge, got %s", room.Phase)
	}
	dstState := room.Players[dst.ID]
	// CompletedOrder is [2, 1, 0, 3]: Q2(C,s1)=1000, Q1(C,s2)=1100, Q0(W,s0)=0, Q3(C,s1)=1000 => total 3100, streak 1.
	if dstState.Score != 3100 || dstState.Streak != 1 {
		t.Fatalf("after merge expected score=3100 streak=1, got score=%d streak=%d", dstState.Score, dstState.Streak)
	}

	// Now override Q0 (middle of CompletedOrder [2, 1, 0, 3]) to correct!
	// Chronological order becomes C(1000), C(1100), C(1200), C(1300) => total 4600, streak 4.
	tr := true
	room.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: dst.PublicID,
		Correct:        &tr,
	}, timer)

	if dstState.Score != 4600 || dstState.Streak != 4 {
		t.Fatalf("after override expected score=4600 streak=4, got score=%d streak=%d", dstState.Score, dstState.Streak)
	}
	if got := dstState.Answers[3].Points; got != 1300 {
		t.Fatalf("expected Q3 streak-4 points=1300, got %d", got)
	}
}

func TestRoomHardenR244OfflineReclaimPrecedenceAndLockIsolation(t *testing.T) {
	room := NewRoom("RM244B", r244QuizSpec())

	// Create players directly to control exact/folded names, Connected, HasEverConnected, Score, PublicID.
	room.Players["id-online"] = &PlayerState{
		ID: "id-online", PublicID: "p1", Name: "Runner", Score: 9999,
		Connected: true, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}
	room.Players["id-never"] = &PlayerState{
		ID: "id-never", PublicID: "p2", Name: "Runner", Score: 8888,
		Connected: false, HasEverConnected: false, Answers: map[int]RoundAnswer{},
	}
	room.Players["id-kicked"] = &PlayerState{
		ID: "id-kicked", PublicID: "p3", Name: "Runner", Score: 7777,
		Connected: false, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}
	room.kickedIDs["id-kicked"] = struct{}{}
	room.Players["id-folded"] = &PlayerState{
		ID: "id-folded", PublicID: "p4", Name: "Runnér", Score: 5000,
		Connected: false, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}
	room.Players["id-exact-low"] = &PlayerState{
		ID: "id-exact-low", PublicID: "p5", Name: "Runner", Score: 100,
		Connected: false, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}
	room.Players["id-exact-tie-b"] = &PlayerState{
		ID: "id-exact-tie-b", PublicID: "p7", Name: "Runner", Score: 250,
		Connected: false, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}
	room.Players["id-exact-tie-a"] = &PlayerState{
		ID: "id-exact-tie-a", PublicID: "p6", Name: "Runner", Score: 250,
		Connected: false, HasEverConnected: true, Answers: map[int]RoundAnswer{},
	}

	// Unlocked reclaim must prefer exactOffline over foldedOffline (even if folded has higher score),
	// ignore online/never-connected/kicked players, and tie-break by Score desc then Name asc then PublicID asc.
	reclaimed, ok, err := room.handleJoinWithCookie("runner", "")
	if err != nil || !ok {
		t.Fatalf("expected offline reclaim success, got ok=%v err=%v", ok, err)
	}
	if reclaimed.ID != "id-exact-tie-a" {
		t.Fatalf("expected exact tie-break winner id-exact-tie-a, got %s", reclaimed.ID)
	}

	// Remove exact matches; reclaim must now fall back to foldedOffline.
	delete(room.Players, "id-exact-low")
	delete(room.Players, "id-exact-tie-a")
	delete(room.Players, "id-exact-tie-b")
	reclaimed, ok, err = room.handleJoinWithCookie("runner", "")
	if err != nil || !ok || reclaimed.ID != "id-folded" {
		t.Fatalf("expected folded fallback id-folded, got id=%s ok=%v err=%v", reclaimed.ID, ok, err)
	}

	// Lock room: cookie reclaim with empty or matching normalized name succeeds, mismatched name fails.
	room.Locked = true
	if p, ok, err := room.handleJoinWithCookie("", "id-folded"); err != nil || !ok || p.ID != "id-folded" {
		t.Fatalf("expected locked cookie reclaim with empty name, got id=%s ok=%v err=%v", p.ID, ok, err)
	}
	if p, ok, err := room.handleJoinWithCookie("RUNNER", "id-folded"); err != nil || !ok || p.ID != "id-folded" {
		t.Fatalf("expected locked cookie reclaim with matching folded name, got id=%s ok=%v err=%v", p.ID, ok, err)
	}
	if _, _, err := room.handleJoinWithCookie("DifferentName", "id-folded"); err != ErrRoomLocked {
		t.Fatalf("expected ErrRoomLocked on mismatched name with cookie, got %v", err)
	}
}

func TestRoomHardenR244SlowClientEvictionIdleReleaseAndExpectedQIndex(t *testing.T) {
	room := NewRoom("RM244C", r244QuizSpec())
	room.WaitForRead = true
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p1, _ := room.handleJoin("UnitA")
	p2, _ := room.handleJoin("UnitB")
	slowConn := r244NewClient(p1.ID, false, 4)
	fastConn := r244NewClient(p2.ID, false, 16)
	room.handleRegister(slowConn)
	room.handleRegister(fastConn)

	// Drain registration frames, then fill slowConn buffer so broadcastLobbyLoop evicts it mid-broadcast.
	r244DrainFrames(slowConn.SendCh)
	r244DrainFrames(fastConn.SendCh)
	for range cap(slowConn.SendCh) {
		if !slowConn.Enqueue([]byte("{}")) {
			t.Fatal("failed to fill slowConn buffer before broadcastLobbyLoop")
		}
	}

	evicted := room.broadcastLobbyLoop()
	if !evicted {
		t.Fatal("expected broadcastLobbyLoop to report eviction")
	}
	if room.Players[p1.ID].Connected {
		t.Fatal("expected evicted player p1 to be marked disconnected")
	}
	if !room.Players[p2.ID].Connected {
		t.Fatal("expected healthy player p2 to remain connected")
	}
	fastFrames := r244DrainFrames(fastConn.SendCh)
	if len(fastFrames) < 2 {
		t.Fatalf("expected follow-up LOBBY_UPDATE after eviction, got %d frames", len(fastFrames))
	}
	var lastLobby LobbyUpdateMsg
	if err := json.Unmarshal(fastFrames[len(fastFrames)-1], &lastLobby); err != nil {
		t.Fatalf("unmarshal final lobby update: %v", err)
	}
	for _, pl := range lastLobby.Players {
		if pl.Name == "UnitA" && pl.Connected {
			t.Fatal("expected UnitA connected=false in final LOBBY_UPDATE")
		}
	}

	// Start Q0 in Reading mode.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if !room.Reading || room.QIndex != 0 {
		t.Fatalf("expected Q0 active in reading mode, got q=%d reading=%v", room.QIndex, room.Reading)
	}

	// HOST_START_TIMER with mismatched ExpectedQuestionIndex must be ignored.
	wrongIdx := 2
	room.handleInbound(InboundMsg{
		IsHost:                true,
		Type:                  "HOST_START_TIMER",
		ExpectedQuestionIndex: &wrongIdx,
	}, timer)
	if !room.Reading {
		t.Fatal("expected mismatched ExpectedQuestionIndex to leave Reading=true")
	}

	// HOST_START_TIMER with matching ExpectedQuestionIndex must clear Reading.
	rightIdx := 0
	room.handleInbound(InboundMsg{
		IsHost:                true,
		Type:                  "HOST_START_TIMER",
		ExpectedQuestionIndex: &rightIdx,
	}, timer)
	if room.Reading {
		t.Fatal("expected matching ExpectedQuestionIndex to clear Reading")
	}

	// HOST_GOTO away from Q0 with 0 answers releases Q0 back to QuestionUnplayed.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	if room.QuestionStatuses[0] != QuestionUnplayed {
		t.Fatalf("expected idle Q0 released to unplayed, got %s", room.QuestionStatuses[0])
	}

	// Record an answer on Q1, then HOST_GOTO Q2; Q1 must remain QuestionActive.
	room.Players[p2.ID].Answers[1] = RoundAnswer{Choice: 1, Correct: true, Points: 1000}
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 2}, timer)
	if room.QuestionStatuses[1] != QuestionActive {
		t.Fatalf("expected answered Q1 to remain active, got %s", room.QuestionStatuses[1])
	}
}

func TestRoomHardenR244ComputeStatsTieBreakersAndWebhookRedaction(t *testing.T) {
	room := NewRoom("RM244D", r244QuizSpec())

	if got := room.computeQuestionStats(0); got != nil {
		t.Fatalf("expected nil stats for unrevealed question, got %+v", got)
	}
	if got := room.computeQuestionStats(-1); got != nil {
		t.Fatalf("expected nil stats for negative index, got %+v", got)
	}
	if got := room.computeQuestionStats(99); got != nil {
		t.Fatalf("expected nil stats for out-of-range index, got %+v", got)
	}

	// Reveal Q0, Q1, and practice Q4, with duplicate index in CompletedOrder.
	room.QuestionStatuses[0] = QuestionRevealed
	room.QuestionStatuses[1] = QuestionRevealed
	room.QuestionStatuses[4] = QuestionRevealed
	room.CompletedOrder = []int{0, 0, 4, 1, 99}

	room.Players["secret-id-alpha"] = &PlayerState{
		ID: "secret-id-alpha", PublicID: "p2", Name: "Alpha", Score: 2000, Streak: 2,
		Answers: map[int]RoundAnswer{
			0: {Correct: true, Points: 1000, ResponseMs: -50}, // clamped to 0
			1: {Correct: true, Points: 1000, ResponseMs: 400},
			4: {Correct: true, Points: 0, ResponseMs: 10}, // practice, ignored in podium stats
		},
	}
	room.Players["secret-id-beta"] = &PlayerState{
		ID: "secret-id-beta", PublicID: "p1", Name: "Alpha", Score: 2000, Streak: 2,
		Answers: map[int]RoundAnswer{
			0: {Correct: true, Points: 1000, ResponseMs: 0},
			1: {Correct: true, Points: 1000, ResponseMs: 400},
		},
	}

	qStats := room.computeQuestionStats(0)
	if qStats == nil || qStats.FastestCorrect == nil {
		t.Fatal("expected non-nil question stats and fastest responder")
	}
	if qStats.FastestCorrect.ResponseMs != 0 || qStats.FastestCorrect.ID != "p1" {
		t.Fatalf("expected PublicID tie-break winner p1 at 0ms, got %+v", qStats.FastestCorrect)
	}

	pStats := room.computePodiumStats()
	if pStats.TotalQuestionsPlayed != 2 {
		t.Fatalf("expected 2 scored questions (deduped, practice skipped), got %d", pStats.TotalQuestionsPlayed)
	}
	if pStats.FastestPlayer == nil || pStats.FastestPlayer.ID != "p1" || pStats.FastestPlayer.AvgResponseMs != 200 {
		t.Fatalf("unexpected fastest podium stat: %+v", pStats.FastestPlayer)
	}
	if pStats.LongestStreakPlayer == nil || pStats.LongestStreakPlayer.ID != "p1" || pStats.LongestStreakPlayer.Streak != 2 {
		t.Fatalf("unexpected longest streak podium stat: %+v", pStats.LongestStreakPlayer)
	}

	standings := room.sortedLeaderboard()
	payload, err := buildWebhookPayload("RM244D", "R244 Title", standings)
	if err != nil {
		t.Fatalf("buildWebhookPayload: %v", err)
	}
	if bytes.Contains(payload, []byte("secret-id-alpha")) || bytes.Contains(payload, []byte("secret-id-beta")) {
		t.Fatalf("webhook payload leaked internal player ID: %s", string(payload))
	}

	// Exercise postWebhookSummaryWithClient offline edge branches.
	room.postWebhookSummaryWithClient(nil, "https://example.invalid/hook", "RM244D", "T", standings)
	room.postWebhookSummaryWithClient(&http.Client{}, "   ", "RM244D", "T", standings)

	nilRespClient := &http.Client{Transport: r244RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	})}
	room.postWebhookSummaryWithClient(nilRespClient, "https://example.invalid/hook", "RM244D", "T", standings)

	bigBodyClient := &http.Client{Transport: r244RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", 80<<10))),
			Header:     make(http.Header),
		}, nil
	})}
	room.postWebhookSummaryWithClient(bigBodyClient, "https://example.invalid/hook", "RM244D", "T", standings)
}

func TestRoomHardenR244ConcurrentActorLifecycleAndBackpressureRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RM244E", r244QuizSpec())
	// Pre-start practiceCount clamp check.
	neg := -5
	over := 99
	if err := room.ConfigureRoom(ctx, nil, &neg, "en"); err != nil {
		t.Fatalf("configure neg: %v", err)
	}
	if room.PracticeCount != 0 {
		t.Fatalf("expected practiceCount clamped to 0, got %d", room.PracticeCount)
	}
	if err := room.ConfigureRoom(ctx, nil, &over, "en"); err != nil {
		t.Fatalf("configure over: %v", err)
	}
	if room.PracticeCount != 2 {
		t.Fatalf("expected practiceCount clamped to 2, got %d", room.PracticeCount)
	}

	room.Start(ctx)
	host := r244NewClient("host-244", true, 32)
	room.Register(host)

	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, _, err := room.JoinOrReclaimPlayer(ctx, "ConcurrentR244", "")
			if err != nil {
				return
			}
			_, _, _ = room.PlayerSession(ctx, p.ID)
			c := r244NewClient(p.ID, false, 8)
			room.Register(c)
			_ = room.SendInbound(InboundMsg{
				PlayerID:      p.ID,
				Type:          "PLAYER_ANSWER",
				QuestionIndex: 0,
				Choice:        idx % 3,
			})
			wfr := idx%2 == 0
			pc := idx % 3
			_ = room.ConfigureRoom(ctx, &wfr, &pc, "en")
			_, _ = room.Info(ctx)
			_, _ = room.Standings(ctx)
			_, _ = room.QuestionSnapshot(ctx, idx%5)
			room.Unregister(c)
		}(i)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 8 {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
		}
	}()
	wg.Wait()

	// Concurrent Stop calls must be idempotent and race-free.
	var stopWG sync.WaitGroup
	for range 4 {
		stopWG.Add(1)
		go func() {
			defer stopWG.Done()
			room.Stop()
		}()
	}
	stopWG.Wait()

	if room.Register(r244NewClient("after-stop", false, 1)) {
		t.Fatal("expected Register after Stop to return false")
	}
	if room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("expected SendInbound after Stop to return false")
	}
}
