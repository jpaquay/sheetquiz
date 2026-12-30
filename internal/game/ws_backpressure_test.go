package game

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func waitAnswerCountEvent(t *testing.T, ctx context.Context, ch <-chan AnswerCountMsg, wantAnswered, wantTotal int) AnswerCountMsg {
	t.Helper()
	for {
		select {
		case ac := <-ch:
			if ac.Answered == wantAnswered && ac.Total == wantTotal {
				return ac
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for ANSWER_COUNT(%d/%d): %v", wantAnswered, wantTotal, ctx.Err())
		}
	}
}

func fillSlowClient(c *ClientConn) {
	c.sendMu.RLock()
	defer c.sendMu.RUnlock()
	if c.closed.Load() || c.SendCh == nil {
		return
	}
	for {
		select {
		case c.SendCh <- []byte("fill"):
		default:
			return
		}
	}
}

// TestSlowPlayerEvictionDuringActiveBroadcastUpdatesCountAndReveals verifies that
// evicting a slow unanswered player's last connection during an active-round broadcast
// marks the player offline, refreshes ANSWER_COUNT, and auto-reveals immediately
// when all remaining connected players have answered.
func TestSlowPlayerEvictionDuringActiveBroadcastUpdatesCountAndReveals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("BCK001", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	pFast, err := room.JoinPlayer(ctx, "FastPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer FastPlayer: %v", err)
	}
	pSlow, err := room.JoinPlayer(ctx, "SlowPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer SlowPlayer: %v", err)
	}

	fast := newStressClient(t, pFast.ID, false)
	slow := &ClientConn{
		ID:     pSlow.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 4),
	}
	if !room.Register(fast.conn) || !room.Register(slow) {
		t.Fatal("failed to register players")
	}
	fast.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "fast lobby")

	// Start Q0 (30s timer so test can only pass via immediate auto-reveal, never timer expiry).
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	fast.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "fast q0")
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "host q0")

	// FastPlayer answers Q0; round must stay active because SlowPlayer is still connected.
	room.SendInbound(InboundMsg{PlayerID: pFast.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := fast.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected fast ack accepted, got %+v", ack)
	}
	waitAnswerCountEvent(t, ctx, host.countCh, 1, 2)

	// Fill SlowPlayer's outbound buffer so the next broadcast deterministically evicts it.
	for len(slow.SendCh) < cap(slow.SendCh) {
		slow.SendCh <- []byte("backlog")
	}

	// Trigger broadcastStateSync via HOST_EXTEND_TIMER.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10})

	// Host must receive updated ANSWER_COUNT(1/1) and immediate REVEAL.
	waitAnswerCountEvent(t, ctx, host.countCh, 1, 1)
	rev := host.waitReveal(t, ctx)
	if rev.QuestionStats == nil || rev.QuestionStats.AnsweredCount != 1 || rev.QuestionStats.CorrectCount != 1 {
		t.Fatalf("unexpected reveal stats after slow eviction: %+v", rev.QuestionStats)
	}
	fast.waitReveal(t, ctx)

	// Verify slow connection was closed with a dropped frame recorded and player marked offline.
	if !slow.closed.Load() {
		t.Fatal("expected slow connection to be evicted and closed")
	}
	if slow.DroppedFrames() == 0 {
		t.Fatal("expected DroppedFrames > 0 for evicted slow client")
	}
	syncAfter := host.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 0
	}, "host reveal state sync")
	if syncAfter.TotalConnected != 1 {
		t.Fatalf("expected TotalConnected=1 after slow eviction, got %d", syncAfter.TotalConnected)
	}
	for _, p := range syncAfter.Players {
		if p.Name == "SlowPlayer" && p.Connected {
			t.Fatalf("SlowPlayer regressed to Connected=true in post-eviction STATE_SYNC: %+v", p)
		}
	}
}

// TestSlowPlayerEvictionDuringRevealRebuildsStateSyncSnapshot verifies that if a
// slow player is evicted while broadcasting the REVEAL frame, the immediately
// following STATE_SYNC snapshot is rebuilt so surviving clients never see a stale
// Connected=true or TotalConnected count.
func TestSlowPlayerEvictionDuringRevealRebuildsStateSyncSnapshot(t *testing.T) {
	room := NewRoom("RVLEVT", newDeterministicStressQuiz())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	hostConn := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	room.handleRegister(hostConn)

	pFast, err := room.handleJoin("Healthy")
	if err != nil {
		t.Fatalf("handleJoin Healthy: %v", err)
	}
	pSlow, err := room.handleJoin("Stalled")
	if err != nil {
		t.Fatalf("handleJoin Stalled: %v", err)
	}
	fastConn := &ClientConn{ID: pFast.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	slowConn := &ClientConn{ID: pSlow.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	room.handleRegister(fastConn)
	room.handleRegister(slowConn)
	room.startQuestion(timer, false)

	// Drain host buffer so we only inspect frames emitted by transitionToReveal.
	for len(hostConn.SendCh) > 0 {
		<-hostConn.SendCh
	}

	// Fill slowConn so REVEAL broadcast fails to enqueue and evicts it.
	for len(slowConn.SendCh) < cap(slowConn.SendCh) {
		slowConn.SendCh <- []byte("fill")
	}

	room.transitionToReveal()

	if !slowConn.closed.Load() {
		t.Fatal("expected stalled player conn to be evicted during REVEAL")
	}
	if slowConn.DroppedFrames() != 1 {
		t.Fatalf("expected DroppedFrames=1, got %d", slowConn.DroppedFrames())
	}

	var sawReveal, sawStateSync, sawLobbyOffline bool
	for len(hostConn.SendCh) > 0 {
		raw := <-hostConn.SendCh
		var probe struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &probe) != nil {
			continue
		}
		switch probe.Type {
		case "REVEAL":
			sawReveal = true
		case "LOBBY_UPDATE":
			var lu LobbyUpdateMsg
			if json.Unmarshal(raw, &lu) == nil {
				for _, p := range lu.Players {
					if p.Name == "Stalled" && !p.Connected {
						sawLobbyOffline = true
					}
				}
			}
		case "STATE_SYNC":
			var ss StateSyncMsg
			if json.Unmarshal(raw, &ss) == nil {
				sawStateSync = true
				if ss.TotalConnected != 1 {
					t.Fatalf("STATE_SYNC after reveal eviction had stale TotalConnected=%d, want 1", ss.TotalConnected)
				}
				for _, p := range ss.Players {
					if p.Name == "Stalled" && p.Connected {
						t.Fatalf("STATE_SYNC after reveal eviction had stale Stalled.Connected=true: %+v", p)
					}
				}
			}
		}
	}
	if !sawReveal || !sawLobbyOffline || !sawStateSync {
		t.Fatalf("expected REVEAL=%v LOBBY_UPDATE(offline)=%v STATE_SYNC=%v", sawReveal, sawLobbyOffline, sawStateSync)
	}
}

// TestSlowPlayerEvictionDuringActiveSendPlayerAckAutoReveals verifies that when
// a slow unanswered player gets evicted while sending a rejected ANSWER_ACK
// (e.g., invalid_choice), the room refreshes ANSWER_COUNT and auto-reveals if
// all remaining connected players have answered.
func TestSlowPlayerEvictionDuringActiveSendPlayerAckAutoReveals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("ACKARV", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	pFast, err := room.JoinPlayer(ctx, "AckFast")
	if err != nil {
		t.Fatalf("JoinPlayer AckFast: %v", err)
	}
	pSlow, err := room.JoinPlayer(ctx, "AckSlow")
	if err != nil {
		t.Fatalf("JoinPlayer AckSlow: %v", err)
	}
	fast := newStressClient(t, pFast.ID, false)
	slow := &ClientConn{
		ID:     pSlow.ID,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, 4),
	}
	if !room.Register(fast.conn) || !room.Register(slow) {
		t.Fatal("failed to register players")
	}
	fast.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "fast lobby")

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	fast.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "fast q0")

	// Fast answers Q0.
	room.SendInbound(InboundMsg{PlayerID: pFast.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := fast.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected fast ack accepted, got %+v", ack)
	}
	waitAnswerCountEvent(t, ctx, host.countCh, 1, 2)

	// Fill slow player buffer and send an invalid choice to trigger sendPlayerAck eviction.
	for len(slow.SendCh) < cap(slow.SendCh) {
		slow.SendCh <- []byte("fill")
	}
	room.SendInbound(InboundMsg{PlayerID: pSlow.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 99})

	waitAnswerCountEvent(t, ctx, host.countCh, 1, 1)
	host.waitReveal(t, ctx)
	if !slow.closed.Load() {
		t.Fatal("expected slow player conn evicted on rejected ANSWER_ACK")
	}
}

// TestSlowPlayerEvictionMultiTabPreservesConnectivity verifies that evicting one
// slow tab for a player leaves their healthy tab connected without flipping the
// player offline or prematurely revealing the active round; only evicting the
// final tab triggers offline transition and auto-reveal.
func TestSlowPlayerEvictionMultiTabPreservesConnectivity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("MTBEVT", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	pAnswered, err := room.JoinPlayer(ctx, "Answered")
	if err != nil {
		t.Fatalf("JoinPlayer Answered: %v", err)
	}
	pMulti, err := room.JoinPlayer(ctx, "MultiTab")
	if err != nil {
		t.Fatalf("JoinPlayer MultiTab: %v", err)
	}
	cAns := newStressClient(t, pAnswered.ID, false)
	slowTab := &ClientConn{ID: pMulti.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
	healthyTab := newStressClient(t, pMulti.ID, false)

	if !room.Register(cAns.conn) || !room.Register(slowTab) || !room.Register(healthyTab.conn) {
		t.Fatal("failed to register clients")
	}
	healthyTab.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "healthyTab lobby")

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	q0Sync := healthyTab.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "healthyTab q0")
	cAns.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "cAns q0")

	// Only pAnswered submits; pMulti has not answered.
	room.SendInbound(InboundMsg{PlayerID: pAnswered.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := cAns.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected cAns ack accepted, got %+v", ack)
	}
	waitAnswerCountEvent(t, ctx, host.countCh, 1, 2)

	// Fill slowTab safely and trigger broadcast -> slowTab evicted, healthyTab stays connected, round stays active.
	fillSlowClient(slowTab)
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
	healthyTab.waitSync(t, ctx, func(m StateSyncMsg) bool {
		return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 && m.EndsAtUnixMs > q0Sync.EndsAtUnixMs
	}, "healthyTab post-extend")

	// Serialize with the room actor loop so broadcastStateSync finishes iterating
	// all clients (including slowTab, regardless of map iteration order).
	qSnap, err := room.QuestionSnapshot(ctx, 0)
	if err != nil || qSnap.Revealed {
		t.Fatalf("round must remain active while healthyTab is still connected: snap=%+v err=%v", qSnap, err)
	}
	if !slowTab.closed.Load() {
		t.Fatal("expected slowTab evicted and closed")
	}
	if got := slowTab.DroppedFrames(); got != 1 {
		t.Fatalf("expected slowTab DroppedFrames=1, got %d", got)
	}
	if healthyTab.conn.closed.Load() {
		t.Fatal("expected healthyTab to remain open")
	}

	// Now disconnect healthyTab (final tab for pMulti) -> round must auto-reveal.
	room.Unregister(healthyTab.conn)
	host.waitReveal(t, ctx)
	<-healthyTab.doneCh
}

// TestReconnectStateReplayAcrossAllPhases deterministically asserts STATE_SYNC
// replay accuracy when a player disconnects and reconnects in every room phase
// and sub-state: lobby, reading, active timer, paused after answering, reveal,
// leaderboard, goto revealed question, reopen, and podium.
func TestReconnectStateReplayAcrossAllPhases(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	room := NewRoom("RPLY01", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	p, err := room.JoinPlayer(ctx, "Replayer")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	reconnect := func(desc string, pred func(StateSyncMsg) bool) StateSyncMsg {
		t.Helper()
		c := newStressClient(t, p.ID, false)
		if !room.Register(c.conn) {
			t.Fatalf("%s: Register failed", desc)
		}
		sync := c.waitSync(t, ctx, pred, desc)
		room.Unregister(c.conn)
		<-c.doneCh
		return sync
	}

	// 1. LOBBY replay.
	sLobby := reconnect("lobby", func(m StateSyncMsg) bool { return m.Phase == PhaseLobby })
	if sLobby.Self == nil || sLobby.Self.ID != p.ID || sLobby.Self.Score != 0 || sLobby.Question != nil {
		t.Fatalf("unexpected lobby replay: self=%+v q=%+v", sLobby.Self, sLobby.Question)
	}

	// 2. QUESTION_ACTIVE (Reading mode) replay.
	waitTrue := true
	if err := room.ConfigureRoom(ctx, &waitTrue, nil, "en"); err != nil {
		t.Fatalf("ConfigureRoom reading=true: %v", err)
	}
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	sReading := reconnect("reading", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.Reading })
	assertNoSpoilers(t, sReading, "reading replay")
	if sReading.RemainingMs <= 0 || sReading.EndsAtUnixMs != 0 {
		t.Fatalf("unexpected reading timer replay: remaining=%d endsAt=%d", sReading.RemainingMs, sReading.EndsAtUnixMs)
	}

	// 3. QUESTION_ACTIVE (Live timer, unanswered) replay.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER"})
	sActive := reconnect("active-unanswered", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && !m.Reading })
	assertNoSpoilers(t, sActive, "active-unanswered replay")
	if sActive.EndsAtUnixMs <= 0 || sActive.RemainingMs != 0 {
		t.Fatalf("unexpected active timer replay: remaining=%d endsAt=%d", sActive.RemainingMs, sActive.EndsAtUnixMs)
	}
	if sActive.Self == nil || sActive.Self.HasAnswered || sActive.Self.LastChoice != -1 {
		t.Fatalf("unexpected active unanswered self replay: %+v", sActive.Self)
	}

	// 4. Answer Q0, pause round, reconnect -> must replay paused remaining_ms + answered choice, zero spoilers/delta.
	ansClient := newStressClient(t, p.ID, false)
	if !room.Register(ansClient.conn) {
		t.Fatal("register ansClient failed")
	}
	ansClient.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && !m.Reading }, "ansClient q0")
	room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := ansClient.waitAck(t, ctx); !ack.Accepted || ack.Choice != 1 {
		t.Fatalf("expected accepted choice 1, got %+v", ack)
	}
	// Note: answering as sole connected player auto-reveals Q0 immediately, so test paused replay on Q1
	// with an anchor player kept connected!
	host.waitReveal(t, ctx)

	// 5. QUESTION_REVEAL replay.
	sReveal := reconnect("reveal-q0", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 0 })
	if sReveal.Question == nil || sReveal.Question.CorrectIndex == nil || *sReveal.Question.CorrectIndex != 1 {
		t.Fatalf("expected revealed correct_index=1, got %+v", sReveal.Question)
	}
	if sReveal.QuestionStats == nil || sReveal.QuestionStats.AnsweredCount != 1 {
		t.Fatalf("expected QuestionStats on reveal replay, got %+v", sReveal.QuestionStats)
	}
	if sReveal.Self == nil || !sReveal.Self.HasAnswered || !sReveal.Self.LastCorrect || sReveal.Self.LastDelta != 1000 {
		t.Fatalf("unexpected reveal self replay: %+v", sReveal.Self)
	}
	for _, entry := range sReveal.Leaderboard {
		if entry.ID == p.ID {
			t.Fatalf("internal player ID leaked in reveal replay leaderboard: %q", entry.ID)
		}
	}

	// 6. LEADERBOARD replay.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard }, "host leaderboard")
	sLB := reconnect("leaderboard", func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard })
	if len(sLB.Leaderboard) != 1 || sLB.Self == nil || sLB.Self.Score != 1000 {
		t.Fatalf("unexpected leaderboard replay: lb=%+v self=%+v", sLB.Leaderboard, sLB.Self)
	}

	// 7. Paused-after-answering replay on Q1 (Text) using an unanswered anchor player.
	waitFalse := false
	if err := room.ConfigureRoom(ctx, &waitFalse, nil, "en"); err != nil {
		t.Fatalf("ConfigureRoom reading=false: %v", err)
	}
	pAnchor, err := room.JoinPlayer(ctx, "Anchor")
	if err != nil {
		t.Fatalf("JoinPlayer Anchor: %v", err)
	}
	anchor := newStressClient(t, pAnchor.ID, false)
	if !room.Register(anchor.conn) {
		t.Fatal("register anchor failed")
	}
	anchor.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLeaderboard }, "anchor leaderboard")

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	anchor.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 }, "anchor q1")

	q1Client := newStressClient(t, p.ID, false)
	if !room.Register(q1Client.conn) {
		t.Fatal("register q1Client failed")
	}
	q1Client.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 1 }, "q1Client q1")
	room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "Alpha"})
	if ack := q1Client.waitAck(t, ctx); !ack.Accepted || ack.Text != "Alpha" {
		t.Fatalf("expected q1 accepted Alpha, got %+v", ack)
	}
	room.Unregister(q1Client.conn)
	<-q1Client.doneCh

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
	anchor.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.Paused }, "anchor paused")

	sPaused := reconnect("paused-q1-answered", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.Paused })
	assertNoSpoilers(t, sPaused, "paused-q1 replay")
	if sPaused.RemainingMs <= 0 || sPaused.EndsAtUnixMs != 0 {
		t.Fatalf("unexpected paused timer replay: remaining=%d endsAt=%d", sPaused.RemainingMs, sPaused.EndsAtUnixMs)
	}
	if sPaused.Self == nil || !sPaused.Self.HasAnswered || sPaused.Self.LastText != "Alpha" || sPaused.Self.LastDelta != 0 || sPaused.Self.LastCorrect || sPaused.Self.RankDelta != 0 {
		t.Fatalf("unexpected paused answered self replay: %+v", sPaused.Self)
	}

	// 8. HOST_GOTO back to revealed Q0 replays reveal state with Q0 answer.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 0 }, "host goto q0 reveal")
	sGoto := reconnect("goto-revealed-q0", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionReveal && m.QuestionIndex == 0 })
	if sGoto.Self == nil || !sGoto.Self.HasAnswered || sGoto.Self.LastChoice != 1 || sGoto.Self.LastDelta != 1000 {
		t.Fatalf("unexpected goto revealed q0 self replay: %+v", sGoto.Self)
	}

	// 9. HOST_REOPEN Q0 replays active state with cleared answer.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 }, "host reopen q0")
	sReopen := reconnect("reopen-q0", func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive && m.QuestionIndex == 0 })
	assertNoSpoilers(t, sReopen, "reopen-q0 replay")
	if sReopen.Self == nil || sReopen.Self.HasAnswered || sReopen.Self.LastChoice != -1 || sReopen.Self.LastDelta != 0 {
		t.Fatalf("unexpected reopen q0 self replay: %+v", sReopen.Self)
	}

	// 10. PODIUM replay.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhasePodium }, "host podium")
	sPodium := reconnect("podium", func(m StateSyncMsg) bool { return m.Phase == PhasePodium })
	if sPodium.Question != nil || sPodium.PodiumStats == nil || len(sPodium.Leaderboard) != 2 {
		t.Fatalf("unexpected podium replay: q=%+v stats=%+v lb=%d", sPodium.Question, sPodium.PodiumStats, len(sPodium.Leaderboard))
	}
}

// TestConcurrentJoinLeaveSlowClientEvictionAndReconnectRace hammers concurrent
// player joins, nickname/cookie reclaims, multi-tab fast+slow connects, leaves,
// host broadcasts, and read-only observers under -race to verify zero panics,
// zero ID leaks, and complete connection cleanup on Hub.Close.
func TestConcurrentJoinLeaveSlowClientEvictionAndReconnectRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	hub := NewHub(30*time.Second, 25*time.Millisecond)
	room, err := hub.CreateRoom(newDeterministicStressQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	host := newStressClient(t, "", true)
	if !room.Register(host.conn) {
		t.Fatal("failed to register host")
	}
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	var (
		mu       sync.Mutex
		allConns = []*ClientConn{host.conn}
		allIDs   = make(map[string]struct{})
		errCount atomic.Int32
		wg       sync.WaitGroup
	)
	track := func(c *ClientConn) {
		mu.Lock()
		allConns = append(allConns, c)
		mu.Unlock()
	}

	// Host drives repeated state transitions and broadcasts.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 30; i++ {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: i % 3})
			if i%2 == 0 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			} else {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			}
		}
	}()

	// Concurrent workers join, connect fast+slow tabs, answer, reclaim, and leave.
	const workers = 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("Churn_%02d", idx)
			p, err := room.JoinPlayer(ctx, name)
			if err != nil {
				errCount.Add(1)
				return
			}
			mu.Lock()
			allIDs[p.ID] = struct{}{}
			mu.Unlock()

			for round := 0; round < 4; round++ {
				// Mix healthy clients with deliberately tiny un-drained slow clients.
				slowTab := &ClientConn{
					ID:     p.ID,
					Conn:   new(websocket.Conn),
					SendCh: make(chan []byte, 1),
				}
				track(slowTab)
				fastTab := &ClientConn{
					ID:     p.ID,
					Conn:   new(websocket.Conn),
					SendCh: make(chan []byte, 32),
				}
				track(fastTab)
				done := make(chan struct{})
				go func(ch <-chan []byte) {
					defer close(done)
					for range ch {
					}
				}(fastTab.SendCh)

				room.Register(slowTab)
				room.Register(fastTab)
				room.SendInbound(InboundMsg{
					PlayerID:      p.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: round % 3,
					Choice:        1,
					Text:          "Alpha",
				})
				if round%2 == 0 {
					_, _, _ = room.JoinOrReclaimPlayer(ctx, strings.ToLower(name), p.ID)
				}
				if idx%3 == 0 {
					room.Unregister(slowTab)
				}
				room.Unregister(fastTab)
				<-done
			}
		}(i)
	}

	// Concurrent observers verify Standings never leak internal player IDs.
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				st, err := room.Standings(ctx)
				if err != nil {
					continue
				}
				mu.Lock()
				for _, entry := range st {
					if _, leaked := allIDs[entry.ID]; leaked {
						errCount.Add(1)
					}
				}
				mu.Unlock()
				_, _ = room.Info(ctx)
			}
		}()
	}

	wg.Wait()
	hub.Close()
	waitForRoomDone(t, room, 2*time.Second)
	<-host.doneCh

	if errCount.Load() != 0 {
		t.Fatalf("encountered %d join/isolation errors under concurrent churn", errCount.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for i, c := range allConns {
		if !c.closed.Load() {
			t.Fatalf("conn %d (host=%v id=%q) remained open after Hub.Close", i, c.IsHost, c.ID)
		}
	}
}

// TestHandleRegisterNilSendChRejectedWithoutLobbyFlap verifies that registering
// a ClientConn with a nil SendCh closes it immediately without adding it to the
// room, flipping player connectivity, or emitting a spurious LOBBY_UPDATE.
func TestHandleRegisterNilSendChRejectedWithoutLobbyFlap(t *testing.T) {
	room := NewRoom("NILSCH", newDeterministicStressQuiz())
	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.handleRegister(host)

	p, err := room.handleJoin("NoChan")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	for len(host.SendCh) > 0 {
		<-host.SendCh
	}

	bad := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: nil}
	room.handleRegister(bad)

	if !bad.closed.Load() {
		t.Fatal("expected nil-SendCh client to be closed")
	}
	if room.ConnectedCount() != 1 {
		t.Fatalf("ConnectedCount = %d, want 1 (host only)", room.ConnectedCount())
	}
	if room.Players[p.ID].Connected {
		t.Fatal("player with nil-SendCh must not be marked Connected")
	}
	if len(host.SendCh) != 0 {
		t.Fatalf("expected zero lobby flap frames, got %d", len(host.SendCh))
	}
}

// TestHandleRegisterFullSendChEvictsWithoutWastedStateSync verifies that when a
// newly registered client's SendCh is already full, broadcastLobby evicts it and
// handleRegister does not subsequently allocate/enqueue a wasted STATE_SYNC.
func TestHandleRegisterFullSendChEvictsWithoutWastedStateSync(t *testing.T) {
	room := NewRoom("FULREG", newDeterministicStressQuiz())
	host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.handleRegister(host)

	p, err := room.handleJoin("FullOnJoin")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}

	slow := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 1)}
	slow.SendCh <- []byte("pre-filled")
	room.handleRegister(slow)

	if !slow.closed.Load() {
		t.Fatal("expected full-buffer client to be evicted and closed on register")
	}
	if got := slow.DroppedFrames(); got != 1 {
		t.Fatalf("DroppedFrames = %d, want 1 (no wasted second enqueue)", got)
	}
	if room.ConnectedCount() != 1 {
		t.Fatalf("ConnectedCount = %d, want 1 (host only)", room.ConnectedCount())
	}
	if room.Players[p.ID].Connected {
		t.Fatal("evicted player must remain Connected=false")
	}
}
