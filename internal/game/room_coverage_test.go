package game

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func newCovQuizSpec(title string) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:          title,
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Prompt:       "Q1",
				Options:      []string{"A", "B", "C", "D"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
			{
				Index:        1,
				Prompt:       "Q2",
				Options:      []string{"Yes", "No"},
				CorrectIndex: 0,
				TimeSec:      0,
			},
		},
	}
}

func TestClientConnNilAndEnqueueBranches(t *testing.T) {
	var nilConn *ClientConn
	if got := nilConn.DroppedFrames(); got != 0 {
		t.Fatalf("nil DroppedFrames = %d, want 0", got)
	}
	if nilConn.Enqueue([]byte("x")) {
		t.Fatal("nil Enqueue should return false")
	}
	nilConn.closeSend() // must not panic

	c := &ClientConn{SendCh: make(chan []byte, 1)}
	if !c.Enqueue([]byte("one")) {
		t.Fatal("expected first Enqueue to succeed")
	}
	if c.Enqueue([]byte("two")) {
		t.Fatal("expected full buffer Enqueue to return false")
	}
	if got := c.DroppedFrames(); got != 1 {
		t.Fatalf("DroppedFrames = %d, want 1", got)
	}
	c.closeSend()
	if c.Enqueue([]byte("three")) {
		t.Fatal("expected closed Enqueue to return false")
	}
}

func TestRoomQueueMethodsClosedFullAndNil(t *testing.T) {
	r := NewRoom("COV1", newCovQuizSpec("Queue Test"))

	if r.Register(nil) {
		t.Fatal("Register(nil) should return false")
	}
	if r.Unregister(nil) {
		t.Fatal("Unregister(nil) should return false")
	}

	// Fill pre-start buffers to exercise non-blocking full branches.
	for i := 0; i < cap(r.lifecycleCh); i++ {
		if !r.enqueueLifecycle(roomEvent{kind: roomEventRegister}) {
			t.Fatalf("enqueueLifecycle failed before capacity at i=%d", i)
		}
	}
	if r.enqueueLifecycle(roomEvent{kind: roomEventRegister}) {
		t.Fatal("expected enqueueLifecycle to return false when pre-start buffer is full")
	}

	for i := 0; i < cap(r.hostInboundCh); i++ {
		if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
			t.Fatalf("host SendInbound failed before capacity at i=%d", i)
		}
	}
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("expected host SendInbound to return false when pre-start buffer is full")
	}

	for i := 0; i < cap(r.playerInboundCh); i++ {
		if !r.SendInbound(InboundMsg{IsHost: false, Type: "ANSWER"}) {
			t.Fatalf("player SendInbound failed before capacity at i=%d", i)
		}
	}
	if r.SendInbound(InboundMsg{IsHost: false, Type: "ANSWER"}) {
		t.Fatal("expected player SendInbound to return false when buffer is full")
	}

	// Exercise shutdown draining queued lifecycle/register/unregister/inbound entries.
	regConn := &ClientConn{Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	unregConn := &ClientConn{Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	liveConn := &ClientConn{Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	r.Clients[liveConn.Conn] = liveConn
	r.RegisterCh <- regConn
	r.UnregisterCh <- unregConn
	r.InboundCh <- InboundMsg{Type: "PING"}
	r.shutdown()
	if r.ConnectedCount() != 0 {
		t.Fatalf("ConnectedCount after shutdown = %d, want 0", r.ConnectedCount())
	}

	// After stopping the room actor, all queue helpers return false.
	r2 := NewRoom("COV2", newCovQuizSpec("Stopped Room"))
	r2.Start(context.Background())
	r2.Stop()
	<-r2.Done()

	dummy := &ClientConn{Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	if r2.Register(dummy) {
		t.Fatal("Register on stopped room should return false")
	}
	if r2.Unregister(dummy) {
		t.Fatal("Unregister on stopped room should return false")
	}
	if r2.enqueueLifecycle(roomEvent{kind: roomEventRegister, client: dummy}) {
		t.Fatal("enqueueLifecycle on stopped room should return false")
	}
	if r2.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("host SendInbound on stopped room should return false")
	}
	if r2.SendInbound(InboundMsg{IsHost: false, Type: "ANSWER"}) {
		t.Fatal("player SendInbound on stopped room should return false")
	}
}

func TestRoomRPCClosedAndCancelledContext(t *testing.T) {
	// Closed room path.
	closed := NewRoom("CLSD", newCovQuizSpec("Closed"))
	closed.Start(context.Background())
	closed.Stop()
	<-closed.Done()

	ctx := context.Background()
	if _, _, err := closed.JoinOrReclaimPlayer(ctx, "Alice", ""); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("JoinOrReclaimPlayer err = %v, want ErrRoomClosed", err)
	}
	if _, _, err := closed.PlayerSession(ctx, "p1"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("PlayerSession err = %v, want ErrRoomClosed", err)
	}
	wfr := true
	if err := closed.ConfigureRoom(ctx, &wfr, nil, "en"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("ConfigureRoom err = %v, want ErrRoomClosed", err)
	}
	if _, err := closed.Info(ctx); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Info err = %v, want ErrRoomClosed", err)
	}
	if _, err := closed.Standings(ctx); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Standings err = %v, want ErrRoomClosed", err)
	}
	if _, err := closed.QuestionSnapshot(ctx, 0); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("QuestionSnapshot err = %v, want ErrRoomClosed", err)
	}

	// Cancelled context when actor is not running and channels are full.
	blocked := NewRoom("BLCK", newCovQuizSpec("Blocked"))
	for i := 0; i < cap(blocked.joinCh); i++ {
		blocked.joinCh <- joinReq{respCh: make(chan joinResp, 1)}
	}
	for i := 0; i < cap(blocked.sessionCh); i++ {
		blocked.sessionCh <- playerSessionReq{respCh: make(chan playerSessionResp, 1)}
	}
	for i := 0; i < cap(blocked.infoCh); i++ {
		blocked.infoCh <- infoReq{respCh: make(chan RoomInfo, 1)}
	}
	for i := 0; i < cap(blocked.standingsCh); i++ {
		blocked.standingsCh <- standingsReq{respCh: make(chan []PlayerState, 1)}
	}
	for i := 0; i < cap(blocked.qSnapCh); i++ {
		blocked.qSnapCh <- qSnapReq{respCh: make(chan qSnapResp, 1)}
	}
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := blocked.JoinOrReclaimPlayer(cancelledCtx, "Alice", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("JoinOrReclaimPlayer cancelled err = %v", err)
	}
	if _, _, err := blocked.PlayerSession(cancelledCtx, "p1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("PlayerSession cancelled err = %v", err)
	}
	if _, err := blocked.Info(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Info cancelled err = %v", err)
	}
	if _, err := blocked.Standings(cancelledCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Standings cancelled err = %v", err)
	}
	if _, err := blocked.QuestionSnapshot(cancelledCtx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("QuestionSnapshot cancelled err = %v", err)
	}

	// Started room with filled configCh exercises ConfigureRoom cancelled branch.
	cfgBlocked := NewRoom("CFG1", newCovQuizSpec("CfgBlocked"))
	cfgBlocked.started.Store(true)
	for i := 0; i < cap(cfgBlocked.configCh); i++ {
		cfgBlocked.configCh <- roomConfigReq{respCh: make(chan error, 1)}
	}
	if err := cfgBlocked.ConfigureRoom(cancelledCtx, &wfr, nil, "en"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ConfigureRoom cancelled err = %v", err)
	}
}

func TestRoomApplyConfigAndHelpers(t *testing.T) {
	r := NewRoom("HLP1", newCovQuizSpec("Helpers"))
	r.maxPlayers.Store(0)
	if got := r.maxPlayersLimit(); got != DefaultMaxPlayers {
		t.Fatalf("maxPlayersLimit(0) = %d, want %d", got, DefaultMaxPlayers)
	}
	r.SetMaxPlayers(10)
	if got := r.maxPlayersLimit(); got != 10 {
		t.Fatalf("maxPlayersLimit(10) = %d, want 10", got)
	}

	// Pre-start ConfigureRoom clamps negative and >2 practice counts.
	wfr := true
	neg := -3
	if err := r.ConfigureRoom(context.Background(), &wfr, &neg, "en"); err != nil {
		t.Fatalf("ConfigureRoom(-3): %v", err)
	}
	if !r.WaitForRead || r.PracticeCount != 0 {
		t.Fatalf("got WaitForRead=%v PracticeCount=%d, want true/0", r.WaitForRead, r.PracticeCount)
	}
	over := 9
	if err := r.ConfigureRoom(context.Background(), nil, &over, "fr"); err != nil {
		t.Fatalf("ConfigureRoom(9): %v", err)
	}
	if r.PracticeCount != 2 {
		t.Fatalf("PracticeCount = %d, want clamped 2", r.PracticeCount)
	}
	if !r.isQuestionPractice(0) {
		t.Fatal("expected index 0 to be a practice question")
	}
	if r.isQuestionPractice(-1) || r.isQuestionPractice(999) {
		t.Fatal("out-of-range isQuestionPractice should return false")
	}

	// Practice count change is ignored once the room leaves lobby.
	r.Phase = PhaseQuestionActive
	zero := 0
	if err := r.applyRoomConfig(nil, &zero, "en"); err != nil {
		t.Fatalf("applyRoomConfig outside lobby: %v", err)
	}
	if r.PracticeCount != 2 {
		t.Fatalf("PracticeCount mutated outside lobby: %d", r.PracticeCount)
	}

	// appendCompletedOrder deduplicates entries.
	r.appendCompletedOrder(0)
	r.appendCompletedOrder(1)
	r.appendCompletedOrder(0)
	if len(r.CompletedOrder) != 2 {
		t.Fatalf("CompletedOrder len = %d, want 2", len(r.CompletedOrder))
	}

	// resolvePlayer handles empty, internal ID, PublicID, and unknown.
	if r.resolvePlayer("   ") != nil {
		t.Fatal("expected nil for blank targetID")
	}
	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	if got := r.resolvePlayer(p.ID); got == nil || got.ID != p.ID {
		t.Fatalf("resolvePlayer by ID failed: %+v", got)
	}
	if got := r.resolvePlayer(p.PublicID); got == nil || got.ID != p.ID {
		t.Fatalf("resolvePlayer by PublicID failed: %+v", got)
	}
	if r.resolvePlayer("missing") != nil {
		t.Fatal("expected nil for unknown player")
	}
}

func TestRoomHandleJoinSessionAndRegisterEdgeCases(t *testing.T) {
	r := NewRoom("JNS1", newCovQuizSpec("JoinSession"))
	r.SetMaxPlayers(1)

	p1, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin Alice: %v", err)
	}
	if _, err := r.handleJoin("   "); !errors.Is(err, ErrEmptyNickname) {
		t.Fatalf("blank join err = %v, want ErrEmptyNickname", err)
	}
	if _, err := r.handleJoin("Bob"); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("full join err = %v, want ErrRoomFull", err)
	}

	// handlePlayerSession branches.
	if _, ok := r.handlePlayerSession("  "); ok {
		t.Fatal("empty playerID session should be false")
	}
	if _, ok := r.handlePlayerSession("nonexistent"); ok {
		t.Fatal("unknown playerID session should be false")
	}
	if ps, ok := r.handlePlayerSession(p1.ID); !ok || ps.ID != p1.ID {
		t.Fatalf("valid session failed: ok=%v ps=%+v", ok, ps)
	}
	r.kickedIDs["kicked-id"] = struct{}{}
	if _, ok := r.handlePlayerSession("kicked-id"); ok {
		t.Fatal("kicked session should be false")
	}

	// handleRegister edge cases.
	r.handleRegister(nil)
	nilConn := &ClientConn{ID: p1.ID, SendCh: make(chan []byte, 1)}
	r.handleRegister(nilConn)
	kickedConn := &ClientConn{ID: "kicked-id", Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}
	r.handleRegister(kickedConn)
	select {
	case frame := <-kickedConn.SendCh:
		var env struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(frame, &env); err != nil || env.Type != "KICKED" {
			t.Fatalf("expected KICKED frame, got %q (err=%v)", string(frame), err)
		}
	default:
		t.Fatal("expected KICKED frame for kicked client")
	}
	unknownConn := &ClientConn{ID: "unknown", Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	r.handleRegister(unknownConn)

	// Podium rejects both joins and session lookups.
	r.Phase = PhasePodium
	if _, err := r.handleJoin("Carol"); !errors.Is(err, ErrRoomEnded) {
		t.Fatalf("podium join err = %v, want ErrRoomEnded", err)
	}
	if _, ok := r.handlePlayerSession(p1.ID); ok {
		t.Fatal("podium session should be false")
	}
}

func TestRoomBeginQuestionTimerLeaderboardAndRecompute(t *testing.T) {
	r := NewRoom("TMR1", newCovQuizSpec("TimerLB"))
	// Prepend one practice question to exercise practice branches in recomputePlayerCompletedPoints.
	one := 1
	if err := r.applyRoomConfig(nil, &one, "en"); err != nil {
		t.Fatalf("applyRoomConfig: %v", err)
	}

	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// No-op when not in active reading phase.
	r.beginQuestionTimer(timer)

	// Reading phase with readingDuration <= 0 and question TimeSec <= 0 falls back to 15s.
	r.QIndex = 2 // TimeSec == 0
	r.Phase = PhaseQuestionActive
	r.Reading = true
	r.readingDuration = 0
	r.beginQuestionTimer(timer)
	if r.Reading {
		t.Fatal("expected Reading=false after beginQuestionTimer")
	}
	if got := r.QDeadline.Sub(r.QStart); got != 15*time.Second {
		t.Fatalf("default duration = %v, want 15s", got)
	}

	// If all connected players already answered, beginQuestionTimer transitions straight to reveal.
	p1, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin Alice: %v", err)
	}
	p2, err := r.handleJoin("Bob")
	if err != nil {
		t.Fatalf("handleJoin Bob: %v", err)
	}
	r.Players[p1.ID].Connected = true
	r.Players[p1.ID].Answers[1] = RoundAnswer{Correct: true, ResponseMs: 1000}
	r.Players[p2.ID].Connected = false
	r.Players[p2.ID].Score = 100
	r.QIndex = 1
	r.Phase = PhaseQuestionActive
	r.Reading = true
	r.readingDuration = 5 * time.Second
	r.beginQuestionTimer(timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("Phase = %s, want QUESTION_REVEAL when all connected answered", r.Phase)
	}

	// sortedLeaderboard orders by score desc, then name asc, and includes RankDelta outside active phase.
	r.Players[p1.ID].Score = 100
	r.Players[p2.ID].Score = 100
	r.prevRanks = map[string]int{p1.ID: 2, p2.ID: 1}
	r.Phase = PhaseLeaderboard
	lb := r.sortedLeaderboard()
	if len(lb) != 2 || lb[0].Name != "Alice" || lb[1].Name != "Bob" {
		t.Fatalf("unexpected leaderboard order: %+v", lb)
	}
	if lb[0].RankDelta != 1 || lb[1].RankDelta != -1 {
		t.Fatalf("unexpected RankDelta: Alice=%d Bob=%d", lb[0].RankDelta, lb[1].RankDelta)
	}

	// recomputePlayerCompletedPoints handles out-of-range, practice, missing, and wrong answers.
	r.CompletedOrder = []int{-1, 99, 0, 1, 2}
	r.Players[p1.ID].Answers = map[int]RoundAnswer{
		0: {Correct: true, Points: 999},  // practice -> forced to 0
		2: {Correct: false, Points: 500}, // wrong -> forced to 0
	}
	r.recomputePlayerCompletedPoints(r.Players[p1.ID])
	if r.Players[p1.ID].Answers[0].Points != 0 {
		t.Fatalf("practice answer points = %d, want 0", r.Players[p1.ID].Answers[0].Points)
	}
	if r.Players[p1.ID].Answers[2].Points != 0 {
		t.Fatalf("wrong answer points = %d, want 0", r.Players[p1.ID].Answers[2].Points)
	}

	// enterPodium transitions to PhasePodium.
	r.enterPodium()
	if r.Phase != PhasePodium {
		t.Fatalf("Phase = %s, want PODIUM", r.Phase)
	}
}

func TestRoomBroadcastJSONAndWebhookPaths(t *testing.T) {
	r := NewRoom("BRW1", newCovQuizSpec("BroadcastWebhook"))
	p1, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	r.Players[p1.ID].Connected = true
	goodConn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	r.addClient(goodConn)

	// Unmarshalable payload returns cleanly.
	r.broadcastJSON(make(chan int))

	// Normal broadcast delivers JSON.
	r.broadcastJSON(map[string]string{"type": "PING"})
	select {
	case msg := <-goodConn.SendCh:
		if string(msg) != `{"type":"PING"}` {
			t.Fatalf("unexpected broadcast payload: %s", string(msg))
		}
	default:
		t.Fatal("expected broadcast message")
	}

	// Full client gets evicted and triggers broadcastLobby.
	fullConn := &ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	fullConn.SendCh <- []byte("busy")
	r.addClient(fullConn)
	r.broadcastJSON(map[string]string{"type": "TEST"})
	if _, stillPresent := r.Clients[fullConn.Conn]; stillPresent {
		t.Fatal("expected full client to be evicted")
	}

	// postWebhookSummaryWithClient: 200 OK, non-2xx, invalid URL, and transport error.
	var gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		gotContentType = req.Header.Get("Content-Type")
		if req.URL.Path == "/fail" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := srv.Client()
	r.postWebhookSummaryWithClient(client, srv.URL+"/ok", r.Code, r.Quiz.Title, []PlayerState{p1})
	if gotContentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", gotContentType)
	}
	r.postWebhookSummaryWithClient(client, srv.URL+"/fail", r.Code, r.Quiz.Title, []PlayerState{p1})
	r.postWebhookSummaryWithClient(client, "://bad-url", r.Code, r.Quiz.Title, []PlayerState{p1})
	r.postWebhookSummaryWithClient(client, "http://127.0.0.1:0/unreachable", r.Code, r.Quiz.Title, []PlayerState{p1})
}
