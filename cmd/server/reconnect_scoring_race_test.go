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
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestWSAuthenticateTokenAndRoleHintFailClosed(t *testing.T) {
	srv, signer, _, room := setupTestServer(t)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	p1, err := room.JoinPlayer(ctx, "TokenAlice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, p1.ID)
	wrongRoomTok := signer.SignPlayer("ZZZZZZ", p1.ID)

	// Build a structurally valid but already-expired token using SignHostWithTTL/VerifyAt isn't enough
	// because Signer.now is unexported outside auth package; instead test tampered, wrong-room,
	// mismatched role, unknown role hint, and explicit invalid token with valid cookies present.
	tamperedTok := playerTok[:len(playerTok)-2] + "00"
	if tamperedTok == playerTok {
		tamperedTok = playerTok[:len(playerTok)-2] + "ff"
	}

	bothCookies := http.Header{}
	bothCookies.Add("Cookie", (&http.Cookie{Name: auth.HostCookieName, Value: hostTok}).String())
	bothCookies.Add("Cookie", (&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok}).String())

	rejectCases := []struct {
		name   string
		query  string
		header http.Header
	}{
		{"wrong room token", "&token=" + url.QueryEscape(wrongRoomTok), nil},
		{"tampered player token", "&token=" + url.QueryEscape(tamperedTok), nil},
		{"player token with role=host", "&role=host&token=" + url.QueryEscape(playerTok), nil},
		{"host token with role=player", "&role=player&token=" + url.QueryEscape(hostTok), nil},
		{"unknown role hint with valid host token", "&role=admin&token=" + url.QueryEscape(hostTok), nil},
		{"unknown role hint with valid cookies", "&role=superuser", bothCookies},
		{"invalid explicit token must not fall back to host cookie", "&token=invalid-token", bothCookies},
		{"wrong-room explicit token must not fall back to player cookie", "&role=player&token=" + url.QueryEscape(wrongRoomTok), bothCookies},
		{"host token with role=player must not fall back to player cookie", "&role=player&token=" + url.QueryEscape(hostTok), bothCookies},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			var opts *websocket.DialOptions
			if tc.header != nil {
				opts = &websocket.DialOptions{HTTPHeader: tc.header}
			}
			conn, resp, dialErr := websocket.Dial(ctx, wsBase+tc.query, opts)
			if conn != nil {
				_ = conn.CloseNow()
			}
			if dialErr == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
				status := 0
				if resp != nil {
					status = resp.StatusCode
				}
				t.Fatalf("%s: got status=%d err=%v, want 401", tc.name, status, dialErr)
			}
		})
	}

	// Cookie-first reconnect WITHOUT ?token= must still succeed for both roles.
	pConn, _, err := websocket.Dial(ctx, wsBase+"&role=player", &websocket.DialOptions{HTTPHeader: bothCookies})
	if err != nil {
		t.Fatalf("cookie-only player dial: %v", err)
	}
	defer pConn.Close(websocket.StatusNormalClosure, "")
	if ok, err := readUntilMatch(ctx, pConn, `"is_host":false`, 6); err != nil || !ok {
		t.Fatalf("expected player STATE_SYNC via cookie, ok=%v err=%v", ok, err)
	}

	hConn, _, err := websocket.Dial(ctx, wsBase+"&role=host", &websocket.DialOptions{HTTPHeader: bothCookies})
	if err != nil {
		t.Fatalf("cookie-only host dial: %v", err)
	}
	defer hConn.Close(websocket.StatusNormalClosure, "")
	if ok, err := readUntilMatch(ctx, hConn, `"is_host":true`, 6); err != nil || !ok {
		t.Fatalf("expected host STATE_SYNC via cookie, ok=%v err=%v", ok, err)
	}
}

func TestWSReconnectSessionKickedAndLateAnswerProtocol(t *testing.T) {
	srv, signer, hub, room := setupTestServer(t)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// HTTP endpoints for session check and cookie-backed locked reclaim.
	sessHandler := handleGetPlayerSession(hub, signer)
	joinHandler := handleJoinRoom(hub, signer)

	pStay, err := room.JoinPlayer(ctx, "StayPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer pStay: %v", err)
	}
	pKick, err := room.JoinPlayer(ctx, "KickPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer pKick: %v", err)
	}

	stayTok := signer.SignPlayer(room.Code, pStay.ID)
	kickTok := signer.SignPlayer(room.Code, pKick.ID)
	hostTok := signer.SignHost(room.Code)

	host := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(hostTok), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	cStay := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(stayTok), nil)
	cKick := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(kickTok), nil)
	cStay.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "stay lobby")
	cKick.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "kick lobby")

	lobby := host.waitLobby(t, ctx, func(m game.LobbyUpdateMsg) bool {
		if len(m.Players) != 2 {
			return false
		}
		for _, p := range m.Players {
			if !p.Connected {
				return false
			}
		}
		return true
	}, "both connected")
	pubByName := make(map[string]string, 2)
	for _, p := range lobby.Players {
		pubByName[p.Name] = p.ID
	}

	// Lock room and start Q0.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_LOCK","locked":true}`)); err != nil {
		t.Fatalf("HOST_LOCK: %v", err)
	}
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Locked }, "room locked")

	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("HOST_NEXT Q0: %v", err)
	}
	cStay.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "stay q0")
	cKick.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "kick q0")

	// StayPlayer submits wrong question index, then valid Q0 answer, then duplicate Q0 answer.
	if err := cStay.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":1,"choice":0}`)); err != nil {
		t.Fatalf("write wrong question: %v", err)
	}
	if ack := cStay.waitAck(t, ctx); ack.Accepted || ack.Reason != "wrong_question" {
		t.Fatalf("wrong_question ack = %+v", ack)
	}
	if err := cStay.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("write valid q0: %v", err)
	}
	if ack := cStay.waitAck(t, ctx); !ack.Accepted || ack.Choice != 0 {
		t.Fatalf("valid q0 ack = %+v", ack)
	}
	if err := cStay.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":1}`)); err != nil {
		t.Fatalf("write duplicate q0: %v", err)
	}
	if ack := cStay.waitAck(t, ctx); ack.Accepted || ack.Reason != "already_answered" {
		t.Fatalf("duplicate q0 ack = %+v", ack)
	}

	// Host kicks KickPlayer while Q0 is active and KickPlayer is still unanswered; triggers reveal.
	kickCmd := fmt.Sprintf(`{"type":"HOST_KICK","target_player_id":%q}`, pubByName["KickPlayer"])
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(kickCmd)); err != nil {
		t.Fatalf("HOST_KICK: %v", err)
	}
	if reason := cKick.waitKicked(t, ctx); reason != "host_kick" {
		t.Fatalf("expected host_kick, got %q", reason)
	}
	<-cKick.doneCh

	rev := host.waitReveal(t, ctx)
	if len(rev.Leaderboard) != 1 || rev.Leaderboard[0].Name != "StayPlayer" {
		t.Fatalf("unexpected reveal leaderboard: %+v", rev.Leaderboard)
	}
	stayScore := rev.Leaderboard[0].Score
	if stayScore <= 0 || stayScore > 1000 {
		t.Fatalf("StayPlayer Q0 score %d out of bounds (0, 1000]", stayScore)
	}

	// Post-reveal answer attempt from StayPlayer is rejected with round_not_active.
	if err := cStay.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("write post-reveal: %v", err)
	}
	if ack := cStay.waitAck(t, ctx); ack.Accepted || ack.Reason != "round_not_active" {
		t.Fatalf("post-reveal ack = %+v, want round_not_active", ack)
	}

	// Kicked player's HTTP session endpoint reports active:false; locked /join rejects their kicked cookie with 409.
	sessRec := httptest.NewRecorder()
	sessReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+strings.ToLower(room.Code)+"/session", nil)
	sessReq.SetPathValue("code", strings.ToLower(room.Code))
	sessReq.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: kickTok})
	sessHandler(sessRec, sessReq)
	if sessRec.Code != http.StatusOK || !strings.Contains(sessRec.Body.String(), `"active":false`) {
		t.Fatalf("kicked /session got status=%d body=%s, want 200 active:false", sessRec.Code, sessRec.Body.String())
	}

	kickJoinRec := httptest.NewRecorder()
	kickJoinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"KickPlayer"}`))
	kickJoinReq.SetPathValue("code", room.Code)
	kickJoinReq.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: kickTok})
	joinHandler(kickJoinRec, kickJoinReq)
	if kickJoinRec.Code != http.StatusConflict {
		t.Fatalf("kicked locked /join got status=%d body=%s, want 409", kickJoinRec.Code, kickJoinRec.Body.String())
	}

	// Valid player cookie reclaims seat on locked room preserving score, and reconnects cleanly.
	stayJoinRec := httptest.NewRecorder()
	stayJoinReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+strings.ToLower(room.Code)+"/join", strings.NewReader(`{"name":"StayPlayer"}`))
	stayJoinReq.SetPathValue("code", strings.ToLower(room.Code))
	stayJoinReq.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: stayTok})
	joinHandler(stayJoinRec, stayJoinReq)
	if stayJoinRec.Code != http.StatusOK {
		t.Fatalf("valid locked /join got status=%d body=%s, want 200", stayJoinRec.Code, stayJoinRec.Body.String())
	}
	var joinResp struct {
		PlayerID    string `json:"player_id"`
		Reclaimed   bool   `json:"reclaimed"`
		PlayerToken string `json:"player_token"`
	}
	if err := json.Unmarshal(stayJoinRec.Body.Bytes(), &joinResp); err != nil {
		t.Fatalf("unmarshal joinResp: %v", err)
	}
	if !joinResp.Reclaimed || joinResp.PlayerID != pStay.ID || joinResp.PlayerToken == "" {
		t.Fatalf("unexpected reclaim resp: %+v", joinResp)
	}

	// Concurrent reconnect by kicked player (must get KICKED) and refreshed StayPlayer (must keep score).
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		reconnKick := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(kickTok), nil)
		if got := reconnKick.waitKicked(t, ctx); got != "host_kick" {
			t.Errorf("kicked reconnect reason = %q, want host_kick", got)
		}
		<-reconnKick.doneCh
	}()
	go func() {
		defer wg.Done()
		reconnStay := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(joinResp.PlayerToken), nil)
		defer reconnStay.close()
		syncMsg := reconnStay.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
			return m.Self != nil && m.Phase == game.PhaseQuestionReveal
		}, "stay reconnect reveal")
		if syncMsg.Self.Score != stayScore || !syncMsg.Self.HasAnswered {
			t.Errorf("StayPlayer reconnect self = %+v, want score=%d hasAnswered=true", syncMsg.Self, stayScore)
		}
	}()
	wg.Wait()

	cStay.close()
}
