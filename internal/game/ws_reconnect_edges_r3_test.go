package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r3DrainTypes(ch <-chan []byte) []string {
	var out []string
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				return out
			}
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &probe); err == nil {
				out = append(out, probe.Type)
			}
		default:
			return out
		}
	}
}

func r3DecodeLastStateSync(t *testing.T, ch <-chan []byte) StateSyncMsg {
	t.Helper()
	var (
		last  StateSyncMsg
		found bool
	)
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				if !found {
					t.Fatal("expected STATE_SYNC before channel closed")
				}
				return last
			}
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(raw, &probe); err == nil && probe.Type == "STATE_SYNC" {
				var msg StateSyncMsg
				if err := json.Unmarshal(raw, &msg); err != nil {
					t.Fatalf("unmarshal STATE_SYNC: %v", err)
				}
				last = msg
				found = true
			}
		default:
			if !found {
				t.Fatal("expected STATE_SYNC in channel")
			}
			return last
		}
	}
}

// TestR3HandleRegisterSameSocketReplacementEdges covers all branches of replacing
// an existing *websocket.Conn entry in handleRegister:
//   - same *ClientConn pointer replays STATE_SYNC without closing or bumping seq
//   - same *websocket.Conn replaced by a new ClientConn for the same player does not flap offline
//   - same *websocket.Conn replaced by a different already-answered player triggers auto-reveal
//   - same *websocket.Conn replaced by a host disconnects the lone player without revealing
func TestR3HandleRegisterSameSocketReplacementEdges(t *testing.T) {
	t.Run("same_client_ptr_replays_sync_without_closing_or_bumping_seq", func(t *testing.T) {
		r := NewRoom("R3S001", newDeterministicStressQuiz())
		p, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("handleJoin: %v", err)
		}
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(c)
		seqBefore := c.connectedSeq
		_ = r3DrainTypes(c.SendCh)

		r.handleRegister(c)
		if c.closed.Load() {
			t.Fatal("same ClientConn re-register must not close SendCh")
		}
		if c.connectedSeq != seqBefore {
			t.Fatalf("connectedSeq changed from %d to %d", seqBefore, c.connectedSeq)
		}
		if r.ConnectedCount() != 1 {
			t.Fatalf("ConnectedCount = %d, want 1", r.ConnectedCount())
		}
		syncMsg := r3DecodeLastStateSync(t, c.SendCh)
		if syncMsg.Self == nil || syncMsg.Self.ID != p.ID {
			t.Fatalf("expected STATE_SYNC for %s, got %+v", p.ID, syncMsg.Self)
		}
	})

	t.Run("same_socket_replaced_by_same_player_no_offline_flap", func(t *testing.T) {
		r := NewRoom("R3S002", newDeterministicStressQuiz())
		p, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("handleJoin: %v", err)
		}
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		r.handleRegister(host)

		sharedSocket := new(websocket.Conn)
		c1 := &ClientConn{ID: p.ID, Conn: sharedSocket, SendCh: make(chan []byte, 8)}
		r.handleRegister(c1)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		// Alice answered as the only player, so start a fresh room without answering first.
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected reveal after lone answer, got %s", r.Phase)
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)
		_ = r3DrainTypes(host.SendCh)

		c2 := &ClientConn{ID: p.ID, Conn: sharedSocket, SendCh: make(chan []byte, 8)}
		r.handleRegister(c2)
		if !c1.closed.Load() {
			t.Fatal("expected superseded c1 to be closed")
		}
		if c2.closed.Load() {
			t.Fatal("expected replacement c2 to stay open")
		}
		if !r.Players[p.ID].Connected {
			t.Fatal("expected player to remain connected after same-player socket swap")
		}
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected phase to remain active, got %s", r.Phase)
		}
		var lobbyCount int
		for {
			select {
			case raw := <-host.SendCh:
				var msg LobbyUpdateMsg
				if err := json.Unmarshal(raw, &msg); err != nil {
					t.Fatalf("unmarshal host frame: %v", err)
				}
				if msg.Type != "LOBBY_UPDATE" {
					t.Fatalf("unexpected host frame type %q on same-player socket swap", msg.Type)
				}
				lobbyCount++
				for _, pl := range msg.Players {
					if pl.PublicID == p.PublicID && !pl.Connected {
						t.Fatal("same-player socket swap must never broadcast Connected=false")
					}
				}
			default:
				goto doneHostDrain
			}
		}
	doneHostDrain:
		if lobbyCount > 1 {
			t.Fatalf("expected at most 1 non-offline LOBBY_UPDATE, got %d", lobbyCount)
		}
		syncMsg := r3DecodeLastStateSync(t, c2.SendCh)
		if syncMsg.Self == nil || syncMsg.Self.ID != p.ID {
			t.Fatalf("expected STATE_SYNC for %s, got %+v", p.ID, syncMsg.Self)
		}
	})

	t.Run("same_socket_replaced_by_other_answered_player_auto_reveals", func(t *testing.T) {
		r := NewRoom("R3S003", newDeterministicStressQuiz())
		pA, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("join Alice: %v", err)
		}
		pB, err := r.handleJoin("Bob")
		if err != nil {
			t.Fatalf("join Bob: %v", err)
		}
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)

		sharedSocket := new(websocket.Conn)
		cA := &ClientConn{ID: pA.ID, Conn: sharedSocket, SendCh: make(chan []byte, 16)}
		cBInit := &ClientConn{ID: pB.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		r.handleRegister(cA)
		r.handleRegister(cBInit)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		// Bob answers; Alice has NOT answered.
		r.handleInbound(InboundMsg{PlayerID: pB.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected active round with Alice unanswered, got %s", r.Phase)
		}
		_ = r3DrainTypes(host.SendCh)

		// Replace Alice's socket entry with a new connection belonging to Bob.
		cBReplace := &ClientConn{ID: pB.ID, Conn: sharedSocket, SendCh: make(chan []byte, 16)}
		r.handleRegister(cBReplace)

		if !cA.closed.Load() {
			t.Fatal("expected Alice's replaced conn to be closed")
		}
		if r.Players[pA.ID].Connected {
			t.Fatal("expected Alice to be marked disconnected")
		}
		if !r.Players[pB.ID].Connected {
			t.Fatal("expected Bob to remain connected")
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected immediate auto-reveal once Bob is the only connected player, got %s", r.Phase)
		}
		syncMsg := r3DecodeLastStateSync(t, cBReplace.SendCh)
		if syncMsg.Phase != PhaseQuestionReveal {
			t.Fatalf("expected replacement Bob conn to receive reveal STATE_SYNC, got %s", syncMsg.Phase)
		}
	})

	t.Run("same_socket_replaced_by_host_disconnects_player_without_revealing", func(t *testing.T) {
		r := NewRoom("R3S004", newDeterministicStressQuiz())
		pA, err := r.handleJoin("Alice")
		if err != nil {
			t.Fatalf("join Alice: %v", err)
		}
		sharedSocket := new(websocket.Conn)
		cA := &ClientConn{ID: pA.ID, Conn: sharedSocket, SendCh: make(chan []byte, 16)}
		r.handleRegister(cA)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected active phase, got %s", r.Phase)
		}

		host := &ClientConn{IsHost: true, Conn: sharedSocket, SendCh: make(chan []byte, 16)}
		r.handleRegister(host)

		if !cA.closed.Load() {
			t.Fatal("expected player conn to be closed when replaced by host")
		}
		if r.Players[pA.ID].Connected {
			t.Fatal("expected player to be disconnected")
		}
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected round to stay active with 0 connected players, got %s", r.Phase)
		}
		if r.ConnectedCount() != 1 || len(r.hostClients) != 1 {
			t.Fatalf("unexpected client counts: total=%d host=%d", r.ConnectedCount(), len(r.hostClients))
		}
	})
}

// TestR3HandleRegisterMaxClientsCapAfterShrink verifies the maxClients capacity guard
// inside handleRegister, including the path where an existing player connection was
// evicted from the replaced socket and triggers syncAfterPlayerDisconnect.
func TestR3HandleRegisterMaxClientsCapAfterShrink(t *testing.T) {
	r := NewRoom("R3CAP1", newDeterministicStressQuiz())
	p1, err := r.handleJoin("P1")
	if err != nil {
		t.Fatalf("join P1: %v", err)
	}
	p2, err := r.handleJoin("P2")
	if err != nil {
		t.Fatalf("join P2: %v", err)
	}
	p3, err := r.handleJoin("P3")
	if err != nil {
		t.Fatalf("join P3: %v", err)
	}

	// Register 6 host conns + 3 conns for P1 + 2 conns for P2 = 11 total clients.
	var hosts []*ClientConn
	for range MaxConnsPerHost {
		hc := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(hc)
		hosts = append(hosts, hc)
	}
	for range MaxConnsPerPlayer {
		r.handleRegister(&ClientConn{ID: p1.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)})
	}
	for range 2 {
		r.handleRegister(&ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)})
	}

	// Register one socket for P3 so we can replace it after lowering maxPlayers.
	p3Sock := new(websocket.Conn)
	p3Conn := &ClientConn{ID: p3.ID, Conn: p3Sock, SendCh: make(chan []byte, 16)}
	r.handleRegister(p3Conn)

	// Start Q0; P1 and P2 answer, P3 does not.
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	r.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	r.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if r.Phase != PhaseQuestionActive {
		t.Fatalf("expected active phase with P3 unanswered, got %s", r.Phase)
	}

	// Shrink maxPlayers to 1 -> maxClients = 1*3 + 6 = 9 (currently 12 clients).
	r.SetMaxPlayers(1)

	// Fresh conn for P2 is rejected cleanly by len(r.Clients) >= maxClients.
	rejected := &ClientConn{ID: p2.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
	r.handleRegister(rejected)
	if !rejected.closed.Load() {
		t.Fatal("expected P2 conn to be closed when room exceeds shrunk maxClients")
	}
	if r.Phase != PhaseQuestionActive {
		t.Fatalf("expected phase unchanged after fresh rejected register, got %s", r.Phase)
	}

	// Replacing P3's sole socket with a new P2 conn removes P3 (11 >= 9), rejects new P2 conn,
	// and must still run syncAfterPlayerDisconnect for P3 -> auto-reveal!
	p2Swap := &ClientConn{ID: p2.ID, Conn: p3Sock, SendCh: make(chan []byte, 8)}
	r.handleRegister(p2Swap)
	if !p3Conn.closed.Load() {
		t.Fatal("expected P3 conn to be closed")
	}
	if !p2Swap.closed.Load() {
		t.Fatal("expected P2 swap conn to be rejected and closed while still over maxClients")
	}
	if r.Players[p3.ID].Connected {
		t.Fatal("expected P3 to be marked disconnected")
	}
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after P3 disconnected on capped socket swap, got %s", r.Phase)
	}
	syncMsg := r3DecodeLastStateSync(t, hosts[0].SendCh)
	if syncMsg.Phase != PhaseQuestionReveal {
		t.Fatalf("expected host reveal STATE_SYNC, got %s", syncMsg.Phase)
	}
}

// TestR3EvictOldestByConnectedSeqPlayerAndHost verifies strict FIFO connectedSeq
// eviction ordering across interleaved unregisters and reconnects for both player
// (MaxConnsPerPlayer) and host (MaxConnsPerHost) connection pools.
func TestR3EvictOldestByConnectedSeqPlayerAndHost(t *testing.T) {
	r := NewRoom("R3SEQ1", newDeterministicStressQuiz())
	p, err := r.handleJoin("Tabber")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	mkPlayer := func() *ClientConn {
		c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(c)
		return c
	}

	c1, c2, c3 := mkPlayer(), mkPlayer(), mkPlayer()
	c4 := mkPlayer() // evicts c1
	c5 := mkPlayer() // evicts c2
	if !c1.closed.Load() || !c2.closed.Load() {
		t.Fatalf("expected c1,c2 evicted; closed=%v,%v", c1.closed.Load(), c2.closed.Load())
	}
	if c3.closed.Load() || c4.closed.Load() || c5.closed.Load() {
		t.Fatal("expected c3,c4,c5 open")
	}

	// Unregister middle conn c4 and stale-unregister already evicted c1.
	r.handleUnregister(c4, timer)
	r.handleUnregister(c1, timer)
	if !c4.closed.Load() || c3.closed.Load() || c5.closed.Load() {
		t.Fatal("unexpected state after unregistering c4 and stale c1")
	}
	if !r.Players[p.ID].Connected {
		t.Fatal("player must stay connected while c3 and c5 remain open")
	}

	// c6 fits without eviction; c7 must evict c3 (lowest connectedSeq).
	c6 := mkPlayer()
	if c3.closed.Load() || c5.closed.Load() || c6.closed.Load() {
		t.Fatal("expected c3,c5,c6 open after c6")
	}
	c7 := mkPlayer()
	if !c3.closed.Load() {
		t.Fatal("expected c3 (oldest connectedSeq) to be evicted by c7")
	}
	if c5.closed.Load() || c6.closed.Load() || c7.closed.Load() {
		t.Fatal("expected c5,c6,c7 open after c7")
	}

	// Host pool: MaxConnsPerHost = 6.
	hosts := make([]*ClientConn, MaxConnsPerHost+2)
	for i := range hosts {
		h := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(h)
		hosts[i] = h
	}
	if !hosts[0].closed.Load() || !hosts[1].closed.Load() {
		t.Fatal("expected oldest two host connections to be evicted")
	}
	for i := 2; i < len(hosts); i++ {
		if hosts[i].closed.Load() {
			t.Fatalf("expected host[%d] to stay open", i)
		}
	}
	if len(r.hostClients) != MaxConnsPerHost {
		t.Fatalf("hostClients = %d, want %d", len(r.hostClients), MaxConnsPerHost)
	}
	if r.ConnectedCount() != MaxConnsPerPlayer+MaxConnsPerHost {
		t.Fatalf("ConnectedCount = %d, want %d", r.ConnectedCount(), MaxConnsPerPlayer+MaxConnsPerHost)
	}
}

// TestR3SlowClientEvictionOnPauseResumeAndExpiredReveal tests slow-client eviction
// triggered both when resuming a paused round with remaining time (broadcastStateSync)
// and when resuming an expired pause (transitionToReveal snapshot rebuild).
func TestR3SlowClientEvictionOnPauseResumeAndExpiredReveal(t *testing.T) {
	t.Run("resume_with_remaining_time_evicts_slow_unanswered_and_auto_reveals", func(t *testing.T) {
		r := NewRoom("R3PR01", newDeterministicStressQuiz())
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)
		pFast, _ := r.handleJoin("Fast")
		pSlow, _ := r.handleJoin("Slow")
		fast := &ClientConn{ID: pFast.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		slow := &ClientConn{ID: pSlow.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(fast)
		r.handleRegister(slow)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		r.handleInbound(InboundMsg{PlayerID: pFast.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		if !r.Paused {
			t.Fatalf("expected room paused (phase=%s slowClosed=%v)", r.Phase, slow.closed.Load())
		}

		// Ensure slow buffer is completely saturated before resume.
		fillSlowClient(slow)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer) // resume

		if !slow.closed.Load() || slow.DroppedFrames() == 0 {
			t.Fatalf("expected slow evicted with drops: closed=%v drops=%d", slow.closed.Load(), slow.DroppedFrames())
		}
		if r.Players[pSlow.ID].Connected {
			t.Fatal("expected slow player marked offline")
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected immediate auto-reveal on resume eviction, got %s", r.Phase)
		}
		syncMsg := r3DecodeLastStateSync(t, host.SendCh)
		if syncMsg.Phase != PhaseQuestionReveal || syncMsg.TotalConnected != 1 || syncMsg.Answered != 1 {
			t.Fatalf("unexpected reveal STATE_SYNC: phase=%s connected=%d answered=%d", syncMsg.Phase, syncMsg.TotalConnected, syncMsg.Answered)
		}
	})

	t.Run("resume_with_zero_remaining_evicts_slow_during_reveal_and_rebuilds_sync", func(t *testing.T) {
		r := NewRoom("R3PR02", newDeterministicStressQuiz())
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)
		pFast, _ := r.handleJoin("Fast")
		pSlow, _ := r.handleJoin("Slow")
		fast := &ClientConn{ID: pFast.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		slow := &ClientConn{ID: pSlow.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(fast)
		r.handleRegister(slow)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r.pausedRemaining = 0
		fillSlowClient(slow)
		_ = r3DrainTypes(host.SendCh)
		_ = r3DrainTypes(fast.SendCh)

		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer) // resume expired -> transitionToReveal

		if !slow.closed.Load() || slow.DroppedFrames() == 0 {
			t.Fatalf("expected slow evicted during reveal: closed=%v drops=%d", slow.closed.Load(), slow.DroppedFrames())
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected reveal phase, got %s", r.Phase)
		}
		syncMsg := r3DecodeLastStateSync(t, fast.SendCh)
		if syncMsg.TotalConnected != 1 {
			t.Fatalf("expected rebuilt reveal snapshot with TotalConnected=1, got %d", syncMsg.TotalConnected)
		}
	})
}

// TestR3SlowClientEvictionDuringKickAndMerge verifies slow-buffer handling during
// HOST_KICK and HOST_MERGE_PLAYER, including merging answers, KICKED reason delivery,
// dropped-frame accounting when a kicked client is saturated, and cascading auto-reveal.
func TestR3SlowClientEvictionDuringKickAndMerge(t *testing.T) {
	t.Run("kick_saturated_player_and_cascade_evict_slow_third_player", func(t *testing.T) {
		r := NewRoom("R3KM01", newDeterministicStressQuiz())
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)
		pA, _ := r.handleJoin("Alice")
		pK, _ := r.handleJoin("Kicked")
		pS, _ := r.handleJoin("Slow")

		cA := &ClientConn{ID: pA.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		cK := &ClientConn{ID: pK.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		cS := &ClientConn{ID: pS.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 8)}
		r.handleRegister(cA)
		r.handleRegister(cK)
		r.handleRegister(cS)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		r.handleInbound(InboundMsg{PlayerID: pA.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)

		fillSlowClient(cK)
		fillSlowClient(cS)

		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: pK.PublicID}, timer)

		if !cK.closed.Load() || cK.DroppedFrames() == 0 {
			t.Fatalf("expected kicked saturated conn closed with drops: closed=%v drops=%d", cK.closed.Load(), cK.DroppedFrames())
		}
		if !cS.closed.Load() || cS.DroppedFrames() == 0 {
			t.Fatalf("expected slow third conn evicted during kick broadcast: closed=%v drops=%d", cS.closed.Load(), cS.DroppedFrames())
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected cascading auto-reveal after kick + slow eviction, got %s", r.Phase)
		}
		// Kicked player cannot re-register.
		rejoin := &ClientConn{ID: pK.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 4)}
		r.handleRegister(rejoin)
		if !rejoin.closed.Load() {
			t.Fatal("expected kicked player re-register to be closed")
		}
	})

	t.Run("merge_sends_merged_reason_overwrites_wrong_answer_and_blocks_source", func(t *testing.T) {
		r := NewRoom("R3KM02", newDeterministicStressQuiz())
		host := &ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
		r.handleRegister(host)
		pSrc, _ := r.handleJoin("Source")
		pDst, _ := r.handleJoin("Dest")

		cSrcFast := &ClientConn{ID: pSrc.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		cSrcSlow := &ClientConn{ID: pSrc.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		cDst := &ClientConn{ID: pDst.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
		r.handleRegister(cSrcFast)
		r.handleRegister(cSrcSlow)
		r.handleRegister(cDst)

		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		// Source gets Q0 right (choice 1), Dest gets Q0 wrong (choice 0).
		r.handleInbound(InboundMsg{PlayerID: pSrc.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
		r.handleInbound(InboundMsg{PlayerID: pDst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected reveal after both answered, got %s", r.Phase)
		}

		// Start Q1 so merge happens mid-round while dst hasn't answered.
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // leaderboard
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // Q1 active
		r.handleInbound(InboundMsg{PlayerID: pDst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "paris"}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected active Q1 with Source unanswered, got %s", r.Phase)
		}

		if cSrcSlow.closed.Load() || cSrcSlow.DroppedFrames() != 0 {
			t.Fatalf("expected cSrcSlow still healthy before merge: closed=%v drops=%d", cSrcSlow.closed.Load(), cSrcSlow.DroppedFrames())
		}
		_ = r3DrainTypes(cSrcFast.SendCh)
		fillSlowClient(cSrcSlow)

		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_MERGE_PLAYER",
			SourcePlayerID: pSrc.PublicID,
			TargetPlayerID: pDst.PublicID,
		}, timer)

		if !cSrcFast.closed.Load() || !cSrcSlow.closed.Load() {
			t.Fatal("expected all source tabs closed on merge")
		}
		if cSrcSlow.DroppedFrames() == 0 {
			t.Fatal("expected slow source tab to record dropped KICKED frame")
		}
		var gotReason string
		for raw := range cSrcFast.SendCh {
			var frame struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &frame); err == nil && frame.Type == "KICKED" {
				gotReason = frame.Reason
			}
		}
		if gotReason != "merged" {
			t.Fatalf("expected KICKED reason=%q, got %q", "merged", gotReason)
		}
		if !r.Players[pDst.ID].Answers[0].Correct {
			t.Fatal("expected Dest Q0 answer to be upgraded to Source's correct answer")
		}
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected Q1 auto-reveal once Source merged into answered Dest, got %s", r.Phase)
		}
		// Source ID is permanently blocked.
		if _, ok := r.handlePlayerSession(pSrc.ID); ok {
			t.Fatal("expected merged source session to be rejected")
		}
	})
}

// TestR3OfflineReclaimTieBreakingAndLockedGuards tests exact-vs-folded reclaim
// precedence, score/name/publicID tie-breaking, HasEverConnected gating, and
// locked-room cookie validation rules.
func TestR3OfflineReclaimTieBreakingAndLockedGuards(t *testing.T) {
	r := NewRoom("R3REC1", newDeterministicStressQuiz())

	// Never-connected offline player must NOT be reclaimed.
	neverConn, _, err := r.handleJoinWithCookie("Ghost", "")
	if err != nil {
		t.Fatalf("join Ghost: %v", err)
	}
	reGhost, reclaimed, err := r.handleJoinWithCookie("Ghost", "")
	if err != nil {
		t.Fatalf("rejoin Ghost: %v", err)
	}
	if reclaimed || reGhost.ID == neverConn.ID {
		t.Fatal("never-connected player must not be reclaimed without cookie")
	}

	// Prepare offline folded candidates with distinct scores and names.
	pCafe1, _, _ := r.handleJoinWithCookie("Café", "")
	pCafe2, _, _ := r.handleJoinWithCookie("Cafè", "")
	pCafe3, _, _ := r.handleJoinWithCookie("cafê", "")
	for _, id := range []string{pCafe1.ID, pCafe2.ID, pCafe3.ID} {
		r.Players[id].HasEverConnected = true
		r.Players[id].Connected = false
	}
	r.Players[pCafe1.ID].Score = 1000
	r.Players[pCafe2.ID].Score = 1000
	r.Players[pCafe3.ID].Score = 2000

	// Folded lookup picks highest score first (pCafe3).
	got, reclaimed, err := r.handleJoinWithCookie("cafe", "")
	if err != nil || !reclaimed || got.ID != pCafe3.ID {
		t.Fatalf("expected reclaim of highest-score folded seat %s, got id=%s reclaimed=%v err=%v", pCafe3.ID, got.ID, reclaimed, err)
	}

	// On equal score, lexicographically smaller Name wins ("Cafè" (U+00E8) < "Café" (U+00E9) in UTF-8).
	r.Players[pCafe3.ID].Score = 500
	got, reclaimed, err = r.handleJoinWithCookie("cafe", "")
	if err != nil || !reclaimed || got.ID != pCafe2.ID {
		t.Fatalf("expected tie-break winner %s (Cafè < Café), got id=%s reclaimed=%v err=%v", pCafe2.ID, got.ID, reclaimed, err)
	}

	// Exact case-insensitive match beats higher-scoring folded match.
	r.Players[pCafe3.ID].Score = 9000
	got, reclaimed, err = r.handleJoinWithCookie("CAFÉ", "")
	if err != nil || !reclaimed || got.ID != pCafe1.ID {
		t.Fatalf("expected exact match %s to beat higher folded score, got id=%s reclaimed=%v err=%v", pCafe1.ID, got.ID, reclaimed, err)
	}

	// Lock the room and verify cookie vs cookieless reclaim rules.
	r.Locked = true
	if _, _, err := r.handleJoinWithCookie("CAFÉ", ""); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for cookieless reclaim when locked, got %v", err)
	}
	if _, _, err := r.handleJoinWithCookie("WrongName", pCafe1.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for mismatched cookie nickname when locked, got %v", err)
	}
	got, reclaimed, err = r.handleJoinWithCookie("", pCafe1.ID)
	if err != nil || !reclaimed || got.ID != pCafe1.ID {
		t.Fatalf("expected empty-name cookie reclaim when locked, got id=%s reclaimed=%v err=%v", got.ID, reclaimed, err)
	}
	got, reclaimed, err = r.handleJoinWithCookie("cafe", pCafe1.ID)
	if err != nil || !reclaimed || got.ID != pCafe1.ID {
		t.Fatalf("expected normalized-name cookie reclaim when locked, got id=%s reclaimed=%v err=%v", got.ID, reclaimed, err)
	}
	// Kicked player's cookie is rejected when locked.
	r.kickedIDs[pCafe1.ID] = struct{}{}
	if _, _, err := r.handleJoinWithCookie("", pCafe1.ID); !errors.Is(err, ErrEmptyNickname) {
		t.Fatalf("expected ErrEmptyNickname for kicked cookie with empty name, got %v", err)
	}
	if _, _, err := r.handleJoinWithCookie("Café", pCafe1.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked for kicked cookie when locked, got %v", err)
	}
	// Tie-breaker fallback to PublicID when score and name are identical.
	a := &PlayerState{Score: 500, Name: "Same", PublicID: "p2"}
	b := &PlayerState{Score: 500, Name: "Same", PublicID: "p10"}
	if !isBetterOfflineReclaim(b, a) {
		t.Fatal("expected lexicographically smaller PublicID 'p10' < 'p2' to win tie-break")
	}
}

// TestR3CookieAndOfflineReclaimActiveRoundNoSpoilers verifies that reconnecting
// mid-question preserves private submission state while withholding answer keys,
// round deltas, and peer internal player IDs.
func TestR3CookieAndOfflineReclaimActiveRoundNoSpoilers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	room := NewRoom("R3NSP1", newDeterministicStressQuiz())
	room.Start(ctx)
	defer room.Stop()

	host := newStressClient(t, "", true)
	room.Register(host.conn)
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	p1, _, err := room.JoinOrReclaimPlayer(ctx, "Alice", "")
	if err != nil {
		t.Fatalf("join Alice: %v", err)
	}
	p2, _, err := room.JoinOrReclaimPlayer(ctx, "Bob", "")
	if err != nil {
		t.Fatalf("join Bob: %v", err)
	}
	c1 := newStressClient(t, p1.ID, false)
	c2 := newStressClient(t, p2.ID, false)
	room.Register(c1.conn)
	room.Register(c2.conn)
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c1 lobby")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "c2 lobby")

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	c1.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive }, "c1 q0")
	c2.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive }, "c2 q0")

	// Alice answers correctly; Bob stays connected and unanswered.
	room.SendInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
	if ack := c1.waitAck(t, ctx); !ack.Accepted {
		t.Fatalf("expected Alice ack accepted, got %+v", ack)
	}

	// Disconnect Alice and reclaim offline seat without cookie.
	room.Unregister(c1.conn)
	<-c1.doneCh

	reclaimed, isReclaim, err := room.JoinOrReclaimPlayer(ctx, "alice", "")
	if err != nil || !isReclaim || reclaimed.ID != p1.ID {
		t.Fatalf("expected offline reclaim of Alice (%s), got id=%s reclaim=%v err=%v", p1.ID, reclaimed.ID, isReclaim, err)
	}
	c1New := newStressClient(t, reclaimed.ID, false)
	room.Register(c1New.conn)
	syncMsg := c1New.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive }, "alice reconnect")

	assertNoSpoilers(t, syncMsg, "active reconnect")
	if syncMsg.Self == nil || !syncMsg.Self.HasAnswered || syncMsg.Self.LastChoice != 1 {
		t.Fatalf("expected Self to preserve answered choice 1, got %+v", syncMsg.Self)
	}
	if syncMsg.Self.LastDelta != 0 || syncMsg.Self.LastCorrect || syncMsg.Self.RankDelta != 0 {
		t.Fatalf("expected pre-reveal deltas redacted in Self, got %+v", syncMsg.Self)
	}
	for _, peer := range syncMsg.Players {
		if peer.ID == p1.ID || peer.ID == p2.ID {
			t.Fatalf("peer list leaked internal player ID %q", peer.ID)
		}
	}

	// Duplicate submission after reconnect must be rejected with already_answered.
	room.SendInbound(InboundMsg{PlayerID: reclaimed.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 2})
	dupAck := c1New.waitAck(t, ctx)
	if dupAck.Accepted || dupAck.Reason != "already_answered" {
		t.Fatalf("expected already_answered ack, got %+v", dupAck)
	}
}

// TestR3ConcurrentReconnectEvictionBackpressureRace exercises concurrent multi-tab
// registration, slow-client eviction, cookie reclaims, lock toggles, player inbound
// bursts, and host priority controls under -race with zero sleeps.
func TestR3ConcurrentReconnectEvictionBackpressureRace(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	quiz := &sheets.QuizSpec{
		SheetID:        "r3-race-quiz",
		Title:          "R3 Race Quiz",
		DefaultTimeSec: 60,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 60},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"C", "D"}, CorrectIndex: 0, TimeSec: 60},
		},
	}

	room := NewRoom("R3RC01", quiz)
	room.Start(ctx)

	host := newStressClient(t, "", true)
	room.Register(host.conn)
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseLobby }, "host lobby")

	const numPlayers = 6
	players := make([]PlayerState, numPlayers)
	for i := range numPlayers {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Racer%d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
	}

	var (
		wg          sync.WaitGroup
		evictedCnt  atomic.Int64
		reclaimCnt  atomic.Int64
		lockToggles atomic.Bool
	)

	// Start Q0.
	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
	host.waitSync(t, ctx, func(m StateSyncMsg) bool { return m.Phase == PhaseQuestionActive }, "host q0")

	// Player reconnect + slow-buffer eviction workers.
	for i := range numPlayers {
		p := players[i]
		wg.Add(1)
		go func(idx int, ps PlayerState) {
			defer wg.Done()
			for step := range 12 {
				bufSize := 1
				if step%2 == 0 {
					bufSize = 4
				}
				c := &ClientConn{
					ID:     ps.ID,
					Conn:   new(websocket.Conn),
					SendCh: make(chan []byte, bufSize),
				}
				if step%3 == 0 {
					fillSlowClient(c)
				}
				if room.Register(c) {
					if step%3 == 0 {
						evictedCnt.Add(1)
					}
					room.SendInbound(InboundMsg{
						PlayerID:      ps.ID,
						Type:          "PLAYER_ANSWER",
						QuestionIndex: idx % 2,
						Choice:        step % 2,
					})
					if step%2 == 1 {
						room.Unregister(c)
					}
				}
				if _, ok, _ := room.JoinOrReclaimPlayer(ctx, ps.Name, ps.ID); ok {
					reclaimCnt.Add(1)
				}
			}
		}(i, p)
	}

	// Host priority control worker: lock toggles, timer extend, pause/resume.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 20 {
			locked := lockToggles.Swap(!lockToggles.Load())
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked})
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 1})
			if i%4 == 0 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
			}
			if i == 10 {
				room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1})
			}
		}
	}()

	wg.Wait()
	room.Stop()

	if room.ConnectedCount() != 0 {
		t.Fatalf("expected ConnectedCount=0 after Stop, got %d", room.ConnectedCount())
	}
	if !host.conn.closed.Load() {
		t.Fatal("expected host conn closed after Stop")
	}
	if evictedCnt.Load() == 0 || reclaimCnt.Load() == 0 {
		t.Fatalf("expected active eviction and reclaim traffic: evicted=%d reclaims=%d", evictedCnt.Load(), reclaimCnt.Load())
	}
}
