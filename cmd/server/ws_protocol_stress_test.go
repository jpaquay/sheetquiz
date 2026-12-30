package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type wsTestClient struct {
	conn     *websocket.Conn
	syncCh   chan game.StateSyncMsg
	lobbyCh  chan game.LobbyUpdateMsg
	ackCh    chan game.AnswerAckMsg
	revealCh chan game.RevealMsg
	kickedCh chan string
	errCh    chan error
	doneCh   chan struct{}
}

func dialWSTestClient(t *testing.T, ctx context.Context, dialURL string, header http.Header) *wsTestClient {
	t.Helper()
	var opts *websocket.DialOptions
	if header != nil {
		opts = &websocket.DialOptions{HTTPHeader: header}
	}
	conn, _, err := websocket.Dial(ctx, dialURL, opts)
	if err != nil {
		t.Fatalf("websocket.Dial(%s): %v", dialURL, err)
	}
	tc := &wsTestClient{
		conn:     conn,
		syncCh:   make(chan game.StateSyncMsg, 128),
		lobbyCh:  make(chan game.LobbyUpdateMsg, 128),
		ackCh:    make(chan game.AnswerAckMsg, 128),
		revealCh: make(chan game.RevealMsg, 32),
		kickedCh: make(chan string, 4),
		errCh:    make(chan error, 1),
		doneCh:   make(chan struct{}),
	}
	go func() {
		defer close(tc.doneCh)
		for {
			_, raw, rerr := conn.Read(ctx)
			if rerr != nil {
				select {
				case tc.errCh <- rerr:
				default:
				}
				return
			}
			var probe struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(raw, &probe); err != nil {
				continue
			}
			switch probe.Type {
			case "STATE_SYNC":
				var msg game.StateSyncMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					select {
					case tc.syncCh <- msg:
					default:
						select {
						case <-tc.syncCh:
						default:
						}
						tc.syncCh <- msg
					}
				}
			case "LOBBY_UPDATE":
				var msg game.LobbyUpdateMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					select {
					case tc.lobbyCh <- msg:
					default:
						select {
						case <-tc.lobbyCh:
						default:
						}
						tc.lobbyCh <- msg
					}
				}
			case "ANSWER_ACK":
				var msg game.AnswerAckMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					tc.ackCh <- msg
				}
			case "REVEAL":
				var msg game.RevealMsg
				if err := json.Unmarshal(raw, &msg); err == nil {
					tc.revealCh <- msg
				}
			case "KICKED":
				select {
				case tc.kickedCh <- probe.Reason:
				default:
				}
			}
		}
	}()
	return tc
}

func (tc *wsTestClient) close() {
	_ = tc.conn.Close(websocket.StatusNormalClosure, "done")
	<-tc.doneCh
}

func (tc *wsTestClient) waitSync(t *testing.T, ctx context.Context, pred func(game.StateSyncMsg) bool, desc string) game.StateSyncMsg {
	t.Helper()
	for {
		select {
		case msg := <-tc.syncCh:
			if pred(msg) {
				return msg
			}
		case err := <-tc.errCh:
			t.Fatalf("ws closed while waiting for STATE_SYNC (%s): %v", desc, err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for STATE_SYNC (%s): %v", desc, ctx.Err())
		}
	}
}

func (tc *wsTestClient) waitLobby(t *testing.T, ctx context.Context, pred func(game.LobbyUpdateMsg) bool, desc string) game.LobbyUpdateMsg {
	t.Helper()
	for {
		select {
		case msg := <-tc.lobbyCh:
			if pred(msg) {
				return msg
			}
		case err := <-tc.errCh:
			t.Fatalf("ws closed while waiting for LOBBY_UPDATE (%s): %v", desc, err)
		case <-ctx.Done():
			t.Fatalf("timed out waiting for LOBBY_UPDATE (%s): %v", desc, ctx.Err())
		}
	}
}

func (tc *wsTestClient) waitAck(t *testing.T, ctx context.Context) game.AnswerAckMsg {
	t.Helper()
	select {
	case msg := <-tc.ackCh:
		return msg
	case err := <-tc.errCh:
		t.Fatalf("ws closed while waiting for ANSWER_ACK: %v", err)
		return game.AnswerAckMsg{}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for ANSWER_ACK: %v", ctx.Err())
		return game.AnswerAckMsg{}
	}
}

func (tc *wsTestClient) waitReveal(t *testing.T, ctx context.Context) game.RevealMsg {
	t.Helper()
	select {
	case msg := <-tc.revealCh:
		return msg
	case err := <-tc.errCh:
		t.Fatalf("ws closed while waiting for REVEAL: %v", err)
		return game.RevealMsg{}
	case <-ctx.Done():
		t.Fatalf("timed out waiting for REVEAL: %v", ctx.Err())
		return game.RevealMsg{}
	}
}

func (tc *wsTestClient) waitKicked(t *testing.T, ctx context.Context) string {
	t.Helper()
	select {
	case reason := <-tc.kickedCh:
		return reason
	case <-ctx.Done():
		t.Fatalf("timed out waiting for KICKED frame: %v", ctx.Err())
		return ""
	}
}

func newDeterministicWSServer(t *testing.T) (*httptest.Server, *auth.Signer, *game.Hub, *game.Room) {
	t.Helper()
	signer, err := auth.NewSigner("test-ws-protocol-stress-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(30*time.Minute, time.Minute)
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "", "", nil, "", ""))

	quiz := &sheets.QuizSpec{
		SheetID:        "ws-protocol-stress-sheet",
		Title:          "WS Protocol Stress Quiz",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "WS Q0 MCQ",
				Options:      []string{"Red", "Green", "Blue"},
				CorrectIndex: 1,
				Explanation:  "Green is correct",
				TimeSec:      30,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "WS Q1 Text",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"Go", "Golang"},
				CorrectAnswer:   "Go",
				Explanation:     "Go is correct",
				TimeSec:         30,
			},
			{
				Index:            2,
				Type:             sheets.QuestionTypeNumber,
				Prompt:           "WS Q2 Number",
				CorrectIndex:     -1,
				AcceptedAnswers:  []string{"25"},
				CorrectAnswer:    "25",
				Tolerance:        0.2,
				PointsMultiplier: 2.0,
				TimeSec:          30,
			},
		},
	}

	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	t.Cleanup(func() {
		hub.Close()
		srv.Close()
	})
	return srv, signer, hub, room
}

// TestWSProtocolAuthOriginTrackerAndReadLimit verifies HTTP upgrade guards,
// wsConnTracker saturation/recovery, and oversized frame isolation.
func TestWSProtocolAuthOriginTrackerAndReadLimit(t *testing.T) {
	signer, err := auth.NewSigner("test-ws-guard-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(30*time.Minute, time.Minute)
	defer hub.Close()

	quiz := &sheets.QuizSpec{
		SheetID:        "ws-guard-sheet",
		Title:          "WS Guard Quiz",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 30},
		},
	}
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	p1, err := room.JoinPlayer(ctx, "GuardP1")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "GuardP2")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	limit := int32(2)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, []string{"allowed.example.test"}, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	hostTok := signer.SignHost(room.Code)
	p1Tok := signer.SignPlayer(room.Code, p1.ID)
	p2Tok := signer.SignPlayer(room.Code, p2.ID)

	// 1. Disallowed Origin -> 403.
	badOriginHdr := http.Header{"Origin": []string{"https://evil.example.test"}}
	_, resp, err := websocket.Dial(ctx, wsBase+"?room="+room.Code+"&token="+url.QueryEscape(hostTok), &websocket.DialOptions{HTTPHeader: badOriginHdr})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got resp=%v err=%v", resp, err)
	}

	// 2. Unknown room -> 404.
	_, resp, err = websocket.Dial(ctx, wsBase+"?room=NOPE99&token="+url.QueryEscape(hostTok), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown room, got resp=%v err=%v", resp, err)
	}

	// 3. Mismatched role hint / invalid token -> 401.
	_, resp, err = websocket.Dial(ctx, wsBase+"?room="+room.Code+"&role=host&token="+url.QueryEscape(p1Tok), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for player token with role=host, got resp=%v err=%v", resp, err)
	}
	_, resp, err = websocket.Dial(ctx, wsBase+"?room="+room.Code+"&role=player&token="+url.QueryEscape(hostTok), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for host token with role=player, got resp=%v err=%v", resp, err)
	}
	_, resp, err = websocket.Dial(ctx, wsBase+"?room="+room.Code+"&token=bogus-token", nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalid token, got resp=%v err=%v", resp, err)
	}

	// 4. Fill tracker capacity (2), assert 3rd gets 503.
	host := dialWSTestClient(t, ctx, wsBase+"?room="+room.Code+"&token="+url.QueryEscape(hostTok), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	c1 := dialWSTestClient(t, ctx, wsBase+"?room="+room.Code+"&token="+url.QueryEscape(p1Tok), nil)
	c1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "p1 lobby")

	_, resp, err = websocket.Dial(ctx, wsBase+"?room="+room.Code+"&token="+url.QueryEscape(p2Tok), nil)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when wsConnTracker saturated, got resp=%v err=%v", resp, err)
	}

	// 5. Oversized frame (> 4096 bytes) terminates c1 and releases tracker slot cleanly.
	oversized := `{"type":"PLAYER_ANSWER","text":"` + strings.Repeat("Z", wsReadLimitBytes+256) + `"}`
	_ = c1.conn.Write(ctx, websocket.MessageText, []byte(oversized))
	select {
	case <-c1.doneCh:
	case <-ctx.Done():
		t.Fatal("timed out waiting for server to close oversized-frame connection")
	}

	// Confirm host observes disconnection via LOBBY_UPDATE, proving server handler teardown completed.
	host.waitLobby(t, ctx, func(m game.LobbyUpdateMsg) bool {
		for _, p := range m.Players {
			if p.Connected {
				return false
			}
		}
		return true
	}, "host sees p1 disconnected")

	// Wait until tracker slot is released (deferred after room.Unregister) and p2 can connect.
	c2URL := wsBase + "?room=" + room.Code + "&token=" + url.QueryEscape(p2Tok)
	var c2 *wsTestClient
	for {
		if tracker.active.Load() < limit {
			c2 = dialWSTestClient(t, ctx, c2URL, nil)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for wsConnTracker slot release")
		default:
			// Yield scheduler without sleeping.
			continue
		}
	}
	defer c2.close()
	c2.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "p2 connected after slot release")
}

// TestWSConcurrentReconnectMidRoundDuplicateSubmissionAndScoring drives a real
// multi-player WebSocket quiz across MCQ, Text, and Number rounds with
// mid-round reconnects, concurrent duplicate submissions, anti-spoiler checks,
// and exact deterministic score/streak/podium assertions.
func TestWSConcurrentReconnectMidRoundDuplicateSubmissionAndScoring(t *testing.T) {
	srv, signer, _, room := newDeterministicWSServer(t)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	host := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	const numPlayers = 8
	players := make([]game.PlayerState, numPlayers)
	tokens := make([]string, numPlayers)
	conns := make([]*wsTestClient, numPlayers)
	for i := 0; i < numPlayers; i++ {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("ProtoPlayer_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
		tokens[i] = signer.SignPlayer(room.Code, p.ID)
		tc := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(tokens[i]), nil)
		tc.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, fmt.Sprintf("p%d lobby", i))
		conns[i] = tc
	}
	defer func() {
		for _, tc := range conns {
			if tc != nil {
				tc.close()
			}
		}
	}()

	// --- Round 0: MCQ (correct choice=1). Even players answer 1; odd players answer 0.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host HOST_NEXT q0: %v", err)
	}
	for i := 0; i < numPlayers; i++ {
		syncMsg := conns[i].waitSync(t, ctx, func(m game.StateSyncMsg) bool {
			return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
		}, fmt.Sprintf("p%d q0 active", i))
		if syncMsg.Question == nil || syncMsg.Question.CorrectIndex != nil || syncMsg.Question.Explanation != "" {
			t.Fatalf("player %d received spoiler on Q0: %+v", i, syncMsg.Question)
		}
	}

	// Keep the last player (anchorIdx) connected and unanswered until the concurrent
	// reconnect + duplicate storm completes, guaranteeing the round stays QUESTION_ACTIVE
	// rather than auto-revealing when sibling sockets drop mid-round.
	anchorIdx := numPlayers - 1
	stormCount := numPlayers - 1

	var roundWg sync.WaitGroup
	var acceptedAcks atomic.Int32
	var dupAcks atomic.Int32
	roundWg.Add(stormCount)
	for i := 0; i < stormCount; i++ {
		go func(idx int) {
			defer roundWg.Done()
			choice := 0
			if idx%2 == 0 {
				choice = 1
			}
			payload := fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":0,"choice":%d}`, choice)
			wrongDup := `{"type":"PLAYER_ANSWER","question_index":0,"choice":2}`
			dialURL := wsBase + "&token=" + url.QueryEscape(tokens[idx])

			if idx < 4 {
				// Answer first, verify accepted ack, reconnect, verify preserved answer & dup rejection.
				if err := conns[idx].conn.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
					t.Errorf("p%d write q0: %v", idx, err)
					return
				}
				ack := conns[idx].waitAck(t, ctx)
				if !ack.Accepted || ack.Choice != choice {
					t.Errorf("p%d expected accepted choice %d, got %+v", idx, choice, ack)
					return
				}
				acceptedAcks.Add(1)

				conns[idx].close()
				reconn := dialWSTestClient(t, ctx, dialURL, nil)
				conns[idx] = reconn
				s := reconn.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
					return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
				}, fmt.Sprintf("p%d reconn q0", idx))
				if s.Self == nil || !s.Self.HasAnswered || s.Self.LastChoice != choice {
					t.Errorf("p%d reconnect lost answered state: %+v", idx, s.Self)
					return
				}
				if err := reconn.conn.Write(ctx, websocket.MessageText, []byte(wrongDup)); err != nil {
					t.Errorf("p%d write dup q0: %v", idx, err)
					return
				}
				dack := reconn.waitAck(t, ctx)
				if dack.Accepted || dack.Reason != "already_answered" {
					t.Errorf("p%d expected already_answered after reconnect, got %+v", idx, dack)
					return
				}
				dupAcks.Add(1)
			} else {
				// Reconnect first, then blast 3 duplicate answers.
				conns[idx].close()
				reconn := dialWSTestClient(t, ctx, dialURL, nil)
				conns[idx] = reconn
				reconn.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
					return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0
				}, fmt.Sprintf("p%d reconn before answer q0", idx))

				for k := 0; k < 3; k++ {
					if err := reconn.conn.Write(ctx, websocket.MessageText, []byte(payload)); err != nil {
						t.Errorf("p%d write burst %d q0: %v", idx, k, err)
						return
					}
				}
				acc := 0
				dup := 0
				for k := 0; k < 3; k++ {
					ack := reconn.waitAck(t, ctx)
					if ack.Accepted {
						acc++
					} else if ack.Reason == "already_answered" {
						dup++
					} else {
						t.Errorf("p%d unexpected ack: %+v", idx, ack)
					}
				}
				if acc != 1 || dup != 2 {
					t.Errorf("p%d expected 1 accepted + 2 dup, got acc=%d dup=%d", idx, acc, dup)
					return
				}
				acceptedAcks.Add(int32(acc))
				dupAcks.Add(int32(dup))
			}
		}(i)
	}
	roundWg.Wait()

	// Now the anchor submits its answer (odd index -> choice 0) to trigger automatic reveal.
	if err := conns[anchorIdx].conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("anchor write q0: %v", err)
	}
	if ack := conns[anchorIdx].waitAck(t, ctx); !ack.Accepted || ack.Choice != 0 {
		t.Fatalf("anchor expected accepted choice 0, got %+v", ack)
	}
	acceptedAcks.Add(1)

	if acceptedAcks.Load() != numPlayers {
		t.Fatalf("expected %d accepted acks on Q0, got %d", numPlayers, acceptedAcks.Load())
	}
	if dupAcks.Load() != 4*1+3*2 {
		t.Fatalf("unexpected duplicate ack total on Q0: %d", dupAcks.Load())
	}

	rev0 := host.waitReveal(t, ctx)
	if rev0.QuestionStats == nil || rev0.QuestionStats.AnsweredCount != numPlayers || rev0.QuestionStats.CorrectCount != numPlayers/2 {
		t.Fatalf("unexpected Q0 reveal stats: %+v", rev0.QuestionStats)
	}
	for i := 0; i < numPlayers; i++ {
		conns[i].waitReveal(t, ctx)
	}

	// --- Round 1: Text ("Go"). All even players answer "golang", odd players answer "rust".
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host leaderboard q0: %v", err)
	}
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLeaderboard }, "leaderboard q0")
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host q1: %v", err)
	}
	for i := 0; i < numPlayers; i++ {
		syncMsg := conns[i].waitSync(t, ctx, func(m game.StateSyncMsg) bool {
			return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 1
		}, fmt.Sprintf("p%d q1 active", i))
		if syncMsg.Question == nil || syncMsg.Question.CorrectAnswer != "" || syncMsg.Question.Explanation != "" {
			t.Fatalf("player %d received spoiler on Q1: %+v", i, syncMsg.Question)
		}
		ans := "rust"
		if i%2 == 0 {
			ans = "golang"
		}
		if err := conns[i].conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":1,"text":%q}`, ans))); err != nil {
			t.Fatalf("p%d write q1: %v", i, err)
		}
		if ack := conns[i].waitAck(t, ctx); !ack.Accepted {
			t.Fatalf("p%d q1 ack rejected: %+v", i, ack)
		}
	}
	host.waitReveal(t, ctx)

	// --- Round 2: Number (25, tol 0.2, 2x multiplier). Even players answer "25.1", odd players answer "30".
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host leaderboard q1: %v", err)
	}
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLeaderboard }, "leaderboard q1")
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host q2: %v", err)
	}
	for i := 0; i < numPlayers; i++ {
		conns[i].waitSync(t, ctx, func(m game.StateSyncMsg) bool {
			return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 2
		}, fmt.Sprintf("p%d q2 active", i))
		ans := "30"
		if i%2 == 0 {
			ans = "25.1"
		}
		if err := conns[i].conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":2,"text":%q}`, ans))); err != nil {
			t.Fatalf("p%d write q2: %v", i, err)
		}
		if ack := conns[i].waitAck(t, ctx); !ack.Accepted {
			t.Fatalf("p%d q2 ack rejected: %+v", i, ack)
		}
	}
	host.waitReveal(t, ctx)

	// Advance to Leaderboard -> Podium and verify exact deterministic scores.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host leaderboard q2: %v", err)
	}
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLeaderboard }, "leaderboard q2")
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host podium: %v", err)
	}
	podium := host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhasePodium }, "podium")
	if podium.PodiumStats == nil || podium.PodiumStats.TotalQuestionsPlayed != 3 || podium.PodiumStats.AvgAccuracyPct != 50 {
		t.Fatalf("unexpected podium stats: %+v", podium.PodiumStats)
	}

	// Even players: Q0=1000 (s1), Q1=1100 (s2), Q2=2*1200=2400 (s3) => 4500. Odd players: 0.
	internalIDs := make(map[string]struct{}, numPlayers)
	for _, p := range players {
		internalIDs[p.ID] = struct{}{}
	}
	for _, entry := range podium.Leaderboard {
		if _, leaked := internalIDs[entry.ID]; leaked {
			t.Fatalf("internal player ID leaked in podium leaderboard: %s", entry.ID)
		}
		var idx int
		if _, err := fmt.Sscanf(entry.Name, "ProtoPlayer_%d", &idx); err != nil {
			t.Fatalf("unexpected player name %q: %v", entry.Name, err)
		}
		if idx%2 == 0 {
			if entry.Score != 4500 || entry.Streak != 3 {
				t.Fatalf("player %s expected score=4500 streak=3, got score=%d streak=%d", entry.Name, entry.Score, entry.Streak)
			}
		} else {
			if entry.Score != 0 || entry.Streak != 0 {
				t.Fatalf("player %s expected score=0 streak=0, got score=%d streak=%d", entry.Name, entry.Score, entry.Streak)
			}
		}
	}
}

// TestWSConcurrentKickedAndMergedClientProtocol verifies over real WebSockets
// that kicked and merged clients receive KICKED frames with accurate reasons,
// cannot reconnect with previously valid signed tokens, and that merging
// preserves the winning answer in reveal scoring.
func TestWSConcurrentKickedAndMergedClientProtocol(t *testing.T) {
	srv, signer, _, room := newDeterministicWSServer(t)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	host := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	pKick, err := room.JoinPlayer(ctx, "ToKick")
	if err != nil {
		t.Fatalf("JoinPlayer pKick: %v", err)
	}
	pMergeSrc, err := room.JoinPlayer(ctx, "MergeSrc")
	if err != nil {
		t.Fatalf("JoinPlayer pMergeSrc: %v", err)
	}
	pMergeDst, err := room.JoinPlayer(ctx, "MergeDst")
	if err != nil {
		t.Fatalf("JoinPlayer pMergeDst: %v", err)
	}

	kickTok := signer.SignPlayer(room.Code, pKick.ID)
	srcTok := signer.SignPlayer(room.Code, pMergeSrc.ID)
	dstTok := signer.SignPlayer(room.Code, pMergeDst.ID)

	cKick := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(kickTok), nil)
	cSrc := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(srcTok), nil)
	cDst := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(dstTok), nil)
	defer cDst.close()

	cKick.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "cKick lobby")
	cSrc.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "cSrc lobby")
	cDst.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "cDst lobby")

	// Wait for host lobby to see all 3 connected players via LOBBY_UPDATE and capture their PublicIDs.
	lobby := host.waitLobby(t, ctx, func(m game.LobbyUpdateMsg) bool {
		if len(m.Players) != 3 {
			return false
		}
		for _, p := range m.Players {
			if !p.Connected {
				return false
			}
		}
		return true
	}, "host sees 3 connected players")
	pubByName := make(map[string]string, 3)
	for _, p := range lobby.Players {
		pubByName[p.Name] = p.ID
	}

	// Start Q0. MergeSrc answers correctly (1); MergeDst answers wrongly (0).
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host next q0: %v", err)
	}
	cSrc.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive }, "cSrc q0")
	cDst.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive }, "cDst q0")
	cKick.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive }, "cKick q0")

	if err := cSrc.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":1}`)); err != nil {
		t.Fatalf("cSrc answer: %v", err)
	}
	cSrc.waitAck(t, ctx)
	if err := cDst.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("cDst answer: %v", err)
	}
	cDst.waitAck(t, ctx)

	// Host merges MergeSrc into MergeDst -> MergeSrc receives KICKED(reason="merged").
	mergeCmd := fmt.Sprintf(`{"type":"HOST_MERGE_PLAYER","source_player_id":%q,"target_player_id":%q}`, pubByName["MergeSrc"], pubByName["MergeDst"])
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(mergeCmd)); err != nil {
		t.Fatalf("host merge: %v", err)
	}
	if reason := cSrc.waitKicked(t, ctx); reason != "merged" {
		t.Fatalf("expected cSrc kicked reason=merged, got %q", reason)
	}
	<-cSrc.doneCh

	// Host kicks ToKick (still unanswered) -> ToKick receives KICKED(reason="host_kick"),
	// and kicking the last unanswered player triggers Q0 REVEAL.
	kickCmd := fmt.Sprintf(`{"type":"HOST_KICK","target_player_id":%q}`, pubByName["ToKick"])
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(kickCmd)); err != nil {
		t.Fatalf("host kick: %v", err)
	}
	if reason := cKick.waitKicked(t, ctx); reason != "host_kick" {
		t.Fatalf("expected cKick kicked reason=host_kick, got %q", reason)
	}
	<-cKick.doneCh

	rev := host.waitReveal(t, ctx)
	if len(rev.Leaderboard) != 1 || rev.Leaderboard[0].Name != "MergeDst" || rev.Leaderboard[0].Score != 1000 {
		t.Fatalf("expected MergeDst to retain merged correct answer (score=1000), got %+v", rev.Leaderboard)
	}

	// Verify neither kicked nor merged player can reconnect with their old valid token.
	for _, tc := range []struct {
		name   string
		tok    string
		reason string
	}{
		{"ToKick", kickTok, "host_kick"},
		{"MergeSrc", srcTok, "host_kick"},
	} {
		reconn := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(tc.tok), nil)
		got := reconn.waitKicked(t, ctx)
		if got == "" {
			t.Fatalf("%s expected KICKED on reconnect", tc.name)
		}
		<-reconn.doneCh
	}
}
