package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/game"
)

// dialRawUnreadWS performs a real RFC 6455 upgrade handshake and intentionally
// never reads from the TCP socket so server-side outbound buffers back up.
func dialRawUnreadWS(t *testing.T, addr, reqPath string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("raw tcp dial: %v", err)
	}
	var keyRaw [16]byte
	if _, err := rand.Read(keyRaw[:]); err != nil {
		_ = conn.Close()
		t.Fatalf("rand key: %v", err)
	}
	wsKey := base64.StdEncoding.EncodeToString(keyRaw[:])
	handshake := "GET " + reqPath + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + wsKey + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(handshake)); err != nil {
		_ = conn.Close()
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		t.Fatalf("unexpected upgrade status: %q (err=%v)", statusLine, err)
	}
	sum := sha1.Sum([]byte(wsKey + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	wantAccept := base64.StdEncoding.EncodeToString(sum[:])
	sawAccept := false
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			t.Fatalf("read handshake header: %v", err)
		}
		if line == "\r\n" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "sec-websocket-accept:") && strings.Contains(line, wantAccept) {
			sawAccept = true
		}
	}
	if !sawAccept {
		_ = conn.Close()
		t.Fatal("missing or mismatched Sec-WebSocket-Accept header")
	}
	return conn
}

// TestWSRealSlowClientBackpressureAndReconnectReplayRace verifies over real
// WebSocket connections that:
//   - a slow/stalled TCP peer never blocks broadcasts to healthy host/players
//   - concurrent join/leave/reconnect churn replays authoritative STATE_SYNC
//     without leaking spoilers or losing answered state
//   - all wsConnTracker slots are released cleanly once sockets close
func TestWSRealSlowClientBackpressureAndReconnectReplayRace(t *testing.T) {
	srv, signer, _, room, tracker := newTrackedWSRoomServer(t, nil)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	hostURL := wsBase + "&token=" + url.QueryEscape(signer.SignHost(room.Code))

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	host := dialWSTestClient(t, ctx, hostURL, nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	// Join one stalled player (never reads TCP socket) and 6 healthy players.
	pSlow, err := room.JoinPlayer(ctx, "SlowTCP")
	if err != nil {
		t.Fatalf("JoinPlayer SlowTCP: %v", err)
	}
	slowPath := "/ws?room=" + url.QueryEscape(room.Code) + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, pSlow.ID))
	rawSlow := dialRawUnreadWS(t, srv.Listener.Addr().String(), slowPath)
	defer rawSlow.Close()

	// Wait until host observes SlowTCP connected via LOBBY_UPDATE.
	host.waitLobby(t, ctx, func(m game.LobbyUpdateMsg) bool {
		for _, p := range m.Players {
			if p.Name == "SlowTCP" && p.Connected {
				return true
			}
		}
		return false
	}, "host sees SlowTCP connected")

	const numHealthy = 6
	players := make([]game.PlayerState, numHealthy)
	clients := make([]*wsTestClient, numHealthy)
	for i := range numHealthy {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Healthy_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
		pURL := wsBase + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, p.ID))
		c := dialWSTestClient(t, ctx, pURL, nil)
		c.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, fmt.Sprintf("healthy %d lobby", i))
		clients[i] = c
	}

	// Start Q0 and push a burst of host state updates while SlowTCP never reads.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host HOST_NEXT: %v", err)
	}
	for i := range numHealthy {
		s := clients[i].waitSync(t, ctx, func(m game.StateSyncMsg) bool {
			return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
		}, fmt.Sprintf("healthy %d q0", i))
		if s.Question == nil || s.Question.CorrectIndex != nil || s.Question.Explanation != "" {
			t.Fatalf("healthy %d received spoiler on Q0: %+v", i, s.Question)
		}
	}

	// Concurrently answer on healthy players, pause/extend broadcasts, and reconnect half of them.
	for i := range 3 {
		cmd := `{"type":"HOST_EXTEND_TIMER","seconds":5}`
		if err := host.conn.Write(ctx, websocket.MessageText, []byte(cmd)); err != nil {
			t.Fatalf("host extend %d: %v", i, err)
		}
	}

	var wg sync.WaitGroup
	for i := range numHealthy {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			payload := fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":0,"choice":%d}`, idx%4)
			if err := clients[idx].conn.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
				t.Errorf("healthy %d answer write: %v", idx, err)
				return
			}
			ack := clients[idx].waitAck(t, ctx)
			if !ack.Accepted || ack.Choice != idx%4 {
				t.Errorf("healthy %d unexpected ack: %+v", idx, ack)
				return
			}
			if idx%2 == 0 {
				// Reconnect mid-round and verify STATE_SYNC replays answered state without spoilers.
				clients[idx].close()
				pURL := wsBase + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, players[idx].ID))
				reconn := dialWSTestClient(t, ctx, pURL, nil)
				clients[idx] = reconn
				s := reconn.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
					return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
				}, fmt.Sprintf("healthy %d reconn q0", idx))
				if s.Question == nil || s.Question.CorrectIndex != nil || s.Question.Explanation != "" {
					t.Errorf("healthy %d reconnect leaked spoiler: %+v", idx, s.Question)
				}
				if s.Self == nil || !s.Self.HasAnswered || s.Self.LastChoice != idx%4 {
					t.Errorf("healthy %d reconnect lost answered state: %+v", idx, s.Self)
				}
			}
		}(i)
	}
	wg.Wait()

	// Host remains fully responsive despite SlowTCP never reading.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_PAUSE"}`)); err != nil {
		t.Fatalf("host pause: %v", err)
	}
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.Paused }, "host paused")

	// Cleanly verify SlowTCP can reconnect with a healthy socket and receive paused STATE_SYNC replay.
	_ = rawSlow.Close()
	slowHealthy := dialWSTestClient(t, ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+slowPath, nil)
	sSlow := slowHealthy.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
		return m.Phase == game.PhaseQuestionActive && m.Paused
	}, "slow player reconnected paused")
	if sSlow.RemainingMs <= 0 || sSlow.EndsAtUnixMs != 0 {
		t.Fatalf("unexpected paused replay for reconnected slow player: remaining=%d endsAt=%d", sSlow.RemainingMs, sSlow.EndsAtUnixMs)
	}
	if sSlow.Question == nil || sSlow.Question.CorrectIndex != nil || sSlow.Question.Explanation != "" {
		t.Fatalf("reconnected slow player received spoiler: %+v", sSlow.Question)
	}

	// Close all clients and confirm zero leaked tracker slots.
	slowHealthy.close()
	for _, c := range clients {
		c.close()
	}
	host.close()
	waitWSActiveZero(t, tracker, 3*time.Second)
}
