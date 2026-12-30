package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
	"github.com/jpaquay/sheetquiz/internal/voice"
)

func newTrackedWSRoomServer(t *testing.T, svc *voice.Service) (*httptest.Server, *auth.Signer, *game.Hub, *game.Room, *wsConnTracker) {
	t.Helper()
	signer, err := auth.NewSigner("ws-reconnect-stress-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	t.Cleanup(hub.Close)

	quiz := &sheets.QuizSpec{
		SheetID:        "ws-reconnect-stress",
		Title:          "WS Reconnect Stress",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0 Alpha", Options: []string{"A", "B", "C", "D"}, CorrectIndex: 1, TimeSec: 30},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1 Beta", Options: []string{"W", "X", "Y", "Z"}, CorrectIndex: 2, TimeSec: 30},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Q2 Gamma", CorrectAnswer: "42", TimeSec: 30},
		},
	}
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	var maxConns int32 = 128
	tracker := &wsConnTracker{limit: &maxConns}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", handleWS(hub, signer, nil, tracker))
	if svc != nil {
		mux.HandleFunc("GET /ws/voice", svc.HandleWS(hub, signer))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, signer, hub, room, tracker
}

func waitWSActiveZero(t *testing.T, tracker *wsConnTracker, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if tracker.active.Load() == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("wsConnTracker leak: active=%d, want 0", tracker.active.Load())
		}
		runtime.Gosched()
	}
}

// TestWSConcurrentHostReconnectEvictionAndPlayerChurn stresses concurrent host
// WebSocket reconnects exceeding MaxConnsPerHost alongside player join/leave/reconnect
// churn and simultaneous answers, asserting clean eviction, intact room state,
// and zero leaked wsConnTracker slots or goroutines.
func TestWSConcurrentHostReconnectEvictionAndPlayerChurn(t *testing.T) {
	srv, signer, _, room, tracker := newTrackedWSRoomServer(t, nil)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	hostURL := wsBase + "&token=" + url.QueryEscape(signer.SignHost(room.Code))

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	runtime.GC()
	baseline := runtime.NumGoroutine()

	const numPlayers = 10
	players := make([]game.PlayerState, numPlayers)
	for i := range numPlayers {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("Churn_%02d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players[i] = p
	}

	// Start a stable anchor host briefly to kick off Q0, then storm host reconnects.
	anchor := dialWSTestClient(t, ctx, hostURL, nil)
	anchor.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "anchor lobby")
	if err := anchor.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("anchor HOST_NEXT: %v", err)
	}
	anchor.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "anchor q0")
	anchor.close()

	var wg sync.WaitGroup
	var hostEvictedOrClosed atomic.Int32
	var hostSynced atomic.Int32

	// Launch concurrent host reconnect storm (well above MaxConnsPerHost).
	const hostBurst = game.MaxConnsPerHost*4 + 4
	for i := range hostBurst {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			conn, _, err := websocket.Dial(ctx, hostURL, nil)
			if err != nil {
				t.Errorf("host[%d] dial: %v", idx, err)
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "host-done")

			readCtx, rCancel := context.WithTimeout(ctx, 2*time.Second)
			defer rCancel()
			found, rerr := readUntilMatch(readCtx, conn, "STATE_SYNC", 12)
			if rerr == nil && found {
				hostSynced.Add(1)
				// Issue benign idempotent host action on surviving connections.
				if idx%3 == 0 {
					_ = conn.Write(readCtx, websocket.MessageText, []byte(`{"type":"HOST_EXTEND_TIMER","seconds":5}`))
				}
			} else {
				hostEvictedOrClosed.Add(1)
			}
			_ = conn.Close(websocket.StatusNormalClosure, "host-cycle")
		}(i)
	}

	// Interleave player join/disconnect/reconnect churn and answers.
	for i := range numPlayers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			pURL := wsBase + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, players[idx].ID))
			for cycle := range 2 {
				conn, _, err := websocket.Dial(ctx, pURL, nil)
				if err != nil {
					t.Errorf("player[%d] cycle %d dial: %v", idx, cycle, err)
					return
				}
				found, rerr := readUntilMatch(ctx, conn, "STATE_SYNC", 15)
				if rerr != nil || !found {
					t.Errorf("player[%d] cycle %d STATE_SYNC: found=%v err=%v", idx, cycle, found, rerr)
					_ = conn.CloseNow()
					return
				}
				ans := fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":0,"choice":%d}`, idx%4)
				_ = conn.Write(ctx, websocket.MessageText, []byte(ans))
				if cycle == 0 {
					_ = conn.Close(websocket.StatusNormalClosure, "reconnect")
				} else {
					_, _ = readUntilMatch(ctx, conn, "ANSWER_ACK", 10)
					_ = conn.Close(websocket.StatusNormalClosure, "done")
				}
			}
		}(i)
	}
	wg.Wait()

	if hostSynced.Load() == 0 {
		t.Fatalf("expected at least one host reconnect to receive STATE_SYNC (synced=%d evicted=%d)", hostSynced.Load(), hostEvictedOrClosed.Load())
	}

	// A fresh final host must reconnect cleanly and be able to finish the room.
	finalHost := dialWSTestClient(t, ctx, hostURL, nil)
	finalHost.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
		return m.Phase == game.PhaseQuestionActive || m.Phase == game.PhaseQuestionReveal
	}, "final host sync")
	if err := finalHost.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_PHASE","phase":"PODIUM"}`)); err != nil {
		t.Fatalf("final HOST_PHASE PODIUM: %v", err)
	}
	finalHost.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhasePodium }, "final host podium")
	finalHost.close()

	waitWSActiveZero(t, tracker, 3*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+4 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak after host reconnect storm: baseline=%d final=%d", baseline, runtime.NumGoroutine())
		}
		runtime.Gosched()
	}
}

// TestWSHostRoomAndVoiceReconnectBargeInIntegration couples real game room /ws
// traffic (host reconnects + player answers + reveal) with full-duplex /ws/voice
// narration, rapid barge-ins, STOP frames, and voice reconnects against a mock
// Gemini Live server under -race.
func TestWSHostRoomAndVoiceReconnectBargeInIntegration(t *testing.T) {
	var upstreamConn atomic.Int32
	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := upstreamConn.Add(1)
		if n == 2 {
			// Inject one transient 503 during concurrent barge-in storm.
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		for {
			_, turnRaw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			marker := byte(0x11)
			complete := false
			if strings.Contains(string(turnRaw), "Q2 Gamma") {
				marker = 0x77
				complete = true
			} else if strings.Contains(string(turnRaw), "Q1 Beta") {
				marker = 0x33
			}
			pcm := base64.StdEncoding.EncodeToString([]byte{marker, marker})
			msg := fmt.Sprintf(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"%s"}}]},"turnComplete":%t}}`, pcm, complete)
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(msg)); err != nil {
				return
			}
		}
	}))
	defer mockGemini.Close()

	svc := voice.NewService(voice.Config{
		APIKey:               "test-api-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		MaxConnsPerRoom:      4,
		MaxGlobalConns:       16,
		TurnBurst:            32,
		TurnInterval:         10 * time.Millisecond,
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 5 * time.Millisecond,
		ReconnectMaxBackoff:  15 * time.Millisecond,
		Sleep:                func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	defer svc.Close()

	srv, signer, _, room, tracker := newTrackedWSRoomServer(t, svc)
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	voiceURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/voice?room=" + url.QueryEscape(room.Code) + "&token=" + url.QueryEscape(signer.SignHost(room.Code))
	hostURL := wsBase + "&token=" + url.QueryEscape(signer.SignHost(room.Code))

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	// Connect 4 players submitting answers while host reconnects and barges in on voice.
	const numPlayers = 4
	var pWG sync.WaitGroup
	for i := range numPlayers {
		p, err := room.JoinPlayer(ctx, fmt.Sprintf("VoicePlayer_%d", i))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		pURL := wsBase + "&token=" + url.QueryEscape(signer.SignPlayer(room.Code, p.ID))
		pc := dialWSTestClient(t, ctx, pURL, nil)
		pc.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "player lobby")
		pWG.Add(1)
		go func(idx int, c *wsTestClient) {
			defer pWG.Done()
			defer c.close()
			// Answer Q0 once active, then disconnect cleanly.
			c.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "player q0")
			_ = c.conn.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"PLAYER_ANSWER","question_index":0,"choice":%d}`, idx%4)))
			c.waitAck(t, ctx)
		}(i, pc)
	}

	// Host drives Q0 on game WS while concurrently hammering voice WS barge-ins.
	host1 := dialWSTestClient(t, ctx, hostURL, nil)
	host1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host1 lobby")
	if err := host1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_NEXT"}`)); err != nil {
		t.Fatalf("host1 HOST_NEXT: %v", err)
	}
	host1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "host1 q0")

	voice1, _, err := websocket.Dial(ctx, voiceURL, nil)
	if err != nil {
		t.Fatalf("dial voice1: %v", err)
	}
	for _, cmd := range []string{
		`{"type":"SPEAK_QUESTION","question_index":0,"lang":"en","request_id":1}`,
		`{"type":"SPEAK_QUESTION","question_index":1,"lang":"en","request_id":2}`,
		`{"type":"STOP"}`,
		`{"type":"SPEAK_QUESTION","question_index":0,"lang":"fr","request_id":3}`,
	} {
		if err := voice1.Write(ctx, websocket.MessageText, []byte(cmd)); err != nil {
			t.Fatalf("voice1 write %s: %v", cmd, err)
		}
	}

	// Drop both host game WS and host voice WS mid-flight, then reconnect both.
	host1.close()
	_ = voice1.CloseNow()
	pWG.Wait()

	host2 := dialWSTestClient(t, ctx, hostURL, nil)
	defer host2.close()
	host2.waitSync(t, ctx, func(m game.StateSyncMsg) bool {
		return m.Phase == game.PhaseQuestionActive || m.Phase == game.PhaseQuestionReveal
	}, "host2 sync")
	if err := host2.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_GOTO","question_index":2}`)); err != nil {
		t.Fatalf("host2 HOST_GOTO 2: %v", err)
	}
	host2.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.QuestionIndex == 2 }, "host2 q2")

	voice2, _, err := websocket.Dial(ctx, voiceURL, nil)
	if err != nil {
		t.Fatalf("dial voice2: %v", err)
	}
	if err := voice2.Write(ctx, websocket.MessageText, []byte(`{"type":"SPEAK_QUESTION","question_index":2,"lang":"en","request_id":42}`)); err != nil {
		t.Fatalf("voice2 write q2: %v", err)
	}

	var gotStart, gotComplete bool
	var gotPCM []byte
	wantPCM := []byte{0x77, 0x77}
	for !(gotStart && gotComplete && len(gotPCM) >= len(wantPCM)) {
		mType, data, err := voice2.Read(ctx)
		if err != nil {
			t.Fatalf("voice2 read: %v", err)
		}
		if mType == websocket.MessageBinary {
			if gotStart {
				for _, b := range data {
					if b != 0x77 {
						t.Fatalf("leaked stale PCM byte 0x%02x after SPEAKING_START(42)", b)
					}
				}
				gotPCM = append(gotPCM, data...)
			}
			continue
		}
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		if ev["type"] == "SPEAKING_START" && ev["request_id"] == float64(42) {
			gotStart = true
		} else if ev["type"] == "TURN_COMPLETE" && gotStart {
			gotComplete = true
		} else if ev["type"] == "ERROR" {
			t.Fatalf("unexpected voice2 ERROR: %v", ev)
		}
	}
	_ = voice2.Close(websocket.StatusNormalClosure, "done")
	if !bytes.Equal(gotPCM, wantPCM) {
		t.Fatalf("voice2 Q2 PCM = %x, want %x", gotPCM, wantPCM)
	}

	host2.close()
	svc.Close()
	waitWSActiveZero(t, tracker, 3*time.Second)
}
