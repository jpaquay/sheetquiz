package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func setRoomLastActivity(r *Room, ts time.Time) {
	r.lastActivityUnixNano.Store(ts.UTC().UnixNano())
}

func TestHubEmptyVsActiveEvictionDoesNotExtendOnReadQueries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	ttl := 10 * time.Minute
	emptyTTL := 2 * time.Minute
	hub := NewHub(ttl, time.Hour)
	hub.emptyTTL = emptyTTL
	defer hub.Close()

	quiz := newTestQuizSpec()
	emptyRoom, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom empty: %v", err)
	}
	activeRoom, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom active: %v", err)
	}

	p, err := emptyRoom.JoinPlayer(ctx, "Ghost")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	hostConn := &ClientConn{
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 16),
	}
	if !activeRoom.Register(hostConn) {
		t.Fatal("failed to register host on activeRoom")
	}
	waitForMsgType(t, hostConn.SendCh, "STATE_SYNC", 2*time.Second)

	// Backdate both rooms past emptyTTL but well before full ttl.
	pastEmpty := time.Now().UTC().Add(-(emptyTTL + 30*time.Second))
	setRoomLastActivity(emptyRoom, pastEmpty)
	setRoomLastActivity(activeRoom, pastEmpty)

	// Read-only queries must NOT touch LastActivity().
	if _, err := emptyRoom.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	if _, err := emptyRoom.Standings(ctx); err != nil {
		t.Fatalf("Standings: %v", err)
	}
	if _, ok, err := emptyRoom.PlayerSession(ctx, p.ID); err != nil || !ok {
		t.Fatalf("PlayerSession = (%v, %v), want (true, nil)", ok, err)
	}
	if _, err := emptyRoom.QuestionSnapshot(ctx, 0); err != nil {
		t.Fatalf("QuestionSnapshot: %v", err)
	}
	if got := emptyRoom.LastActivity(); !got.Equal(pastEmpty) {
		t.Fatalf("read-only queries bumped LastActivity: got %v, want %v", got, pastEmpty)
	}

	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("SweepExpired past emptyTTL = %d, want 1", swept)
	}
	waitForRoomDone(t, emptyRoom, 2*time.Second)
	if _, ok := hub.GetRoom(emptyRoom.Code); ok {
		t.Fatal("emptyRoom should have been evicted")
	}
	if _, ok := hub.GetRoom(activeRoom.Code); !ok {
		t.Fatal("activeRoom should remain registered before full ttl")
	}

	// Backdate activeRoom past full ttl and confirm SweepExpired closes hostConn.
	setRoomLastActivity(activeRoom, time.Now().UTC().Add(-(ttl + time.Second)))
	if swept := hub.SweepExpired(); swept != 1 {
		t.Fatalf("SweepExpired past ttl = %d, want 1", swept)
	}
	waitForRoomDone(t, activeRoom, 2*time.Second)
	if !hostConn.closed.Load() {
		t.Fatal("expected hostConn to be closed when activeRoom was evicted")
	}
}

func TestHubMaxRoomsInlineSweepSelectivelyEvictsOnlyExpired(t *testing.T) {
	hub := NewHubWithMaxRooms(10*time.Minute, time.Hour, 2)
	hub.emptyTTL = 2 * time.Minute
	defer hub.Close()

	quiz := newTestQuizSpec()
	roomA, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom A: %v", err)
	}
	roomB, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom B: %v", err)
	}

	hostB := &ClientConn{
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 16),
	}
	if !roomB.Register(hostB) {
		t.Fatal("failed to register host on roomB")
	}
	waitForMsgType(t, hostB.SendCh, "STATE_SYNC", 2*time.Second)

	// Both rooms are past emptyTTL, but only empty roomA should be evicted inline.
	stale := time.Now().UTC().Add(-3 * time.Minute)
	setRoomLastActivity(roomA, stale)
	setRoomLastActivity(roomB, stale)

	roomC, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom C after selective inline sweep: %v", err)
	}
	waitForRoomDone(t, roomA, 2*time.Second)
	if _, ok := hub.GetRoom(roomA.Code); ok {
		t.Fatal("expired empty roomA should be evicted")
	}
	if _, ok := hub.GetRoom(roomB.Code); !ok {
		t.Fatal("active roomB must survive selective inline sweep")
	}
	if _, ok := hub.GetRoom(roomC.Code); !ok {
		t.Fatal("new roomC should be registered")
	}
	if isChannelClosed(roomB.Done()) {
		t.Fatal("active roomB should still be running")
	}

	// Capacity is now full with two non-expired rooms (B connected, C fresh).
	if _, err := hub.CreateRoom(quiz); !errors.Is(err, ErrTooManyRooms) {
		t.Fatalf("CreateRoom D err = %v, want ErrTooManyRooms", err)
	}
	if _, ok := hub.GetRoom(roomB.Code); !ok {
		t.Fatal("roomB must remain registered after ErrTooManyRooms")
	}
	if _, ok := hub.GetRoom(roomC.Code); !ok {
		t.Fatal("roomC must remain registered after ErrTooManyRooms")
	}
}

func TestHubCloseDrainsQueuedEventsAndClosesAllConns(t *testing.T) {
	r := NewRoom("DRN1", newCovQuizSpec("Drain"))
	liveConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	lifeReg := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	lifeUnreg := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	legacyReg := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	legacyUnreg := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}

	r.addClient(liveConn)
	r.lifecycleCh <- roomEvent{kind: roomEventRegister, client: lifeReg}
	r.lifecycleCh <- roomEvent{kind: roomEventUnregister, client: lifeUnreg}
	r.RegisterCh <- legacyReg
	r.UnregisterCh <- legacyUnreg
	r.hostInboundCh <- InboundMsg{IsHost: true, Type: "HOST_NEXT"}
	r.playerInboundCh <- InboundMsg{Type: "PLAYER_ANSWER"}
	r.InboundCh <- InboundMsg{Type: "PING"}

	r.shutdown()

	if r.ConnectedCount() != 0 {
		t.Fatalf("ConnectedCount after shutdown = %d, want 0", r.ConnectedCount())
	}
	for name, c := range map[string]*ClientConn{
		"liveConn":    liveConn,
		"lifeReg":     lifeReg,
		"lifeUnreg":   lifeUnreg,
		"legacyReg":   legacyReg,
		"legacyUnreg": legacyUnreg,
	} {
		if !c.closed.Load() {
			t.Fatalf("%s was not closed during shutdown", name)
		}
	}
}

func TestRoomClientCapEvictionAndAddClientReplacement(t *testing.T) {
	r := NewRoom("CAP1", newCovQuizSpec("ClientCap"))
	r.SetMaxPlayers(1)
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}

	// Replacing a ClientConn mapped to the same *websocket.Conn closes the old entry.
	sharedWS := new(websocket.Conn)
	oldConn := &ClientConn{ID: p.ID, Conn: sharedWS, SendCh: make(chan []byte, 4)}
	newConn := &ClientConn{ID: p.ID, Conn: sharedWS, SendCh: make(chan []byte, 4)}
	r.addClient(oldConn)
	r.addClient(newConn)
	if !oldConn.closed.Load() {
		t.Fatal("expected replaced oldConn to be closed")
	}
	if got := r.ConnectedCount(); got != 1 {
		t.Fatalf("ConnectedCount after replace = %d, want 1", got)
	}

	// Fill r.Clients up to maxClients = maxPlayers*MaxConnsPerPlayer + MaxConnsPerHost.
	maxClients := r.maxPlayersLimit()*MaxConnsPerPlayer + MaxConnsPerHost
	for len(r.Clients) < maxClients {
		r.addClient(&ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)})
	}
	// Extra player connection must be rejected and closed without evicting existing clients.
	extra := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	r.handleRegister(extra)
	if !extra.closed.Load() {
		t.Fatal("expected extra player conn to be closed when room hits maxClients")
	}
	if got := r.ConnectedCount(); got != maxClients {
		t.Fatalf("ConnectedCount = %d, want %d", got, maxClients)
	}

	// Defensive nil / stale calls must not panic and must close orphaned SendCh.
	r.removeClient(nil)
	r.removeClient(&ClientConn{})
	r.handleUnregister(nil, timer)
	stale := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}
	r.handleUnregister(stale, timer)
	if !stale.closed.Load() {
		t.Fatal("expected stale conn closed by handleUnregister")
	}
}

func TestRoomHostFailoverOnSlowHostEvictionAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("HFO1", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	// host1 has a tiny buffer so it gets evicted when broadcasts pile up.
	host1 := &ClientConn{
		IsHost: true,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 1),
	}
	host2 := newStressClient(t, "", true)
	if !room.Register(host1) || !room.Register(host2.conn) {
		t.Fatal("failed to register host1/host2")
	}
	host2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host2 lobby")

	p1, err := room.JoinPlayer(ctx, "FailoverP1")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "FailoverP2")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}
	c1 := newStressClient(t, p1.ID, false)
	c2 := newStressClient(t, p2.ID, false)
	if !room.Register(c1.conn) || !room.Register(c2.conn) {
		t.Fatal("failed to register players")
	}
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c1 lobby")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c2 lobby")

	// Trigger multiple broadcasts without draining host1 so host1 is evicted.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "c1 q0")
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	host2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.Paused }, "host2 paused")
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	host2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && !m.Paused }, "host2 resumed")

	// Synchronize with actor to verify slow host1 was evicted cleanly while host2 survived.
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !host1.closed.Load() {
		t.Fatal("expected slow host1 to be evicted and closed")
	}
	if host2.conn.closed.Load() {
		t.Fatal("expected healthy host2 to stay open after host1 eviction")
	}

	// Player 1 answers while host2 is active -> host2 receives ANSWER_COUNT.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected p1 ack accepted, got %+v", ack)
	}
	select {
	case ac := <-host2.countCh:
		if ac.Answered != 1 || ac.Total != 2 {
			t.Fatalf("unexpected ANSWER_COUNT on host2: %+v", ac)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for ANSWER_COUNT on host2")
	}

	// Disconnect host2 completely mid-question, then connect host3 (full host failover).
	room.Unregister(host2.conn)
	if _, err := room.Info(ctx); err != nil {
		t.Fatalf("Info after host2 drop: %v", err)
	}
	host3 := newStressClient(t, "", true)
	if !room.Register(host3.conn) {
		t.Fatal("failed to register failover host3")
	}
	sync3 := host3.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0
	}, "host3 failover sync")
	if !sync3.IsHost || len(sync3.Questions) != len(room.Quiz.Questions) {
		t.Fatalf("host3 missing host nav: is_host=%v questions=%d", sync3.IsHost, len(sync3.Questions))
	}
	if sync3.Answered != 1 || sync3.TotalConnected != 2 {
		t.Fatalf("host3 wrong answer counts: answered=%d total=%d", sync3.Answered, sync3.TotalConnected)
	}

	// host3 completes the round cleanly via HOST_NEXT -> reveal -> PODIUM.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host3.waitReveal(t, ctx)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
	host3.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhasePodium }, "host3 podium")
}

func TestRoomSlowPlayerEvictionDuringAckTriggersLobbyUpdate(t *testing.T) {
	r := NewRoom("ACKV", newCovQuizSpec("AckEvict"))
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	r.handleRegister(hostConn)

	p, err := r.handleJoin("SlowAck")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	slowConn := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	r.handleRegister(slowConn)
	r.startQuestion(timer, false)
	if !r.Players[p.ID].Connected {
		t.Fatal("expected player connected before sendPlayerAck eviction")
	}

	// Fill slowConn's buffer completely so sendPlayerAck fails to enqueue and evicts it.
	for len(slowConn.SendCh) < cap(slowConn.SendCh) {
		slowConn.SendCh <- []byte("fill")
	}

	// Drain previous frames on hostConn so we can observe the eviction LOBBY_UPDATE.
	for {
		select {
		case <-hostConn.SendCh:
		default:
			goto drained
		}
	}
drained:

	r.sendPlayerAck(p.ID, false, 0, 0, "", "invalid_choice")
	if !slowConn.closed.Load() {
		t.Fatal("expected slowConn to be evicted and closed during sendPlayerAck")
	}
	if r.Players[p.ID].Connected {
		t.Fatal("expected player marked disconnected after slowConn eviction")
	}

	sawOffline := false
	for {
		select {
		case raw := <-hostConn.SendCh:
			var msg LobbyUpdateMsg
			if err := json.Unmarshal(raw, &msg); err == nil && msg.Type == "LOBBY_UPDATE" {
				if len(msg.Players) == 1 && !msg.Players[0].Connected {
					sawOffline = true
				}
			}
		default:
			goto checked
		}
	}
checked:
	if !sawOffline {
		t.Fatal("expected host to receive LOBBY_UPDATE marking slow player disconnected")
	}

	// Calling sendToClient on an already-evicted conn closes its SendCh cleanly.
	orphan := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	orphan.SendCh <- []byte("full")
	if r.sendToClient(orphan, []byte("drop")) {
		t.Fatal("sendToClient on unregistered conn should return false")
	}
	if !orphan.closed.Load() {
		t.Fatal("expected orphan conn to be closed by sendToClient")
	}
}

func TestRoomMalformedInboundMessagesAndDuplicateFieldGuards(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Malformed Inbound Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:           0,
				Type:            sheets.QuestionTypeNumber,
				Prompt:          "What is 6*7?",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"42"},
				CorrectAnswer:   "42",
				Tolerance:       0.1,
				TimeSec:         15,
			},
		},
	}
	r := NewRoom("MAL1", quiz)
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	p, err := r.handleJoin("Tester")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	r.handleRegister(c)

	malformed := []InboundMsg{
		{},
		{IsHost: true, Type: ""},
		{IsHost: true, Type: "NONEXISTENT_TYPE"},
		{IsHost: true, Type: "HOST_PHASE", Phase: Phase("INVALID_PHASE")},
		{IsHost: true, Type: "HOST_GOTO", QuestionIndex: -999},
		{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 999},
		{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: -1},
		{IsHost: true, Type: "HOST_START_TIMER"},
		{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: -10},
		{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0},
		{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 9999},
		{PlayerID: p.ID, Type: "HOST_NEXT"},
		{PlayerID: p.ID, Type: "UNKNOWN_PLAYER_CMD"},
	}
	for i, msg := range malformed {
		r.handleInbound(msg, timer)
		if r.Phase != PhaseLobby || len(r.Players) != 1 {
			t.Fatalf("malformed msg %d (%+v) mutated room state: phase=%s players=%d", i, msg, r.Phase, len(r.Players))
		}
	}

	// Start number question and ensure non-numeric / NaN / Inf answers are accepted as wrong (no panic/score).
	r.startQuestion(timer, false)
	for _, raw := range []string{"not-a-number", "NaN", "Inf", "-Inf"} {
		delete(r.Players[p.ID].Answers, 0)
		r.Phase = PhaseQuestionActive
		r.QDeadline = time.Now().UTC().Add(time.Minute)
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: raw}, timer)
		ans, ok := r.Players[p.ID].Answers[0]
		if !ok || ans.Correct || ans.Points != 0 {
			t.Fatalf("number input %q produced unexpected answer: ok=%v ans=%+v", raw, ok, ans)
		}
	}

	// Concurrent malformed SendInbound calls must not panic or race with room shutdown.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				r.SendInbound(InboundMsg{PlayerID: p.ID, Type: fmt.Sprintf("BAD_%d_%d", id, j)})
			}
		}(i)
	}
	wg.Wait()
}
