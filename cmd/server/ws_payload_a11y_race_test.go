package main

import (
	"context"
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
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestDecodeWSInboundPlayerAnswerValidation(t *testing.T) {
	invalid := []struct {
		name string
		raw  string
	}{
		{"missing question_index", `{"type":"PLAYER_ANSWER","choice":0}`},
		{"null question_index", `{"type":"PLAYER_ANSWER","question_index":null,"choice":0}`},
		{"empty payload", `{"type":"PLAYER_ANSWER"}`},
		{"float question_index", `{"type":"PLAYER_ANSWER","question_index":0.5,"choice":0}`},
		{"float choice", `{"type":"PLAYER_ANSWER","question_index":0,"choice":1.2}`},
		{"string choice", `{"type":"PLAYER_ANSWER","question_index":0,"choice":"0"}`},
		{"trailing garbage", `{"type":"PLAYER_ANSWER","question_index":0,"choice":0}{}`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := decodeWSInbound([]byte(tc.raw)); ok {
				t.Fatalf("decodeWSInbound(%s) succeeded, want rejection", tc.raw)
			}
		})
	}

	// Omitted/null choice must decode as Choice=-1 (not silently 0) so MCQ rejects it.
	for _, raw := range []string{
		`{"type":"PLAYER_ANSWER","question_index":0}`,
		`{"type":"PLAYER_ANSWER","question_index":0,"choice":null}`,
		`{"type":"PLAYER_ANSWER","question_index":0,"text":"Paris"}`,
	} {
		msg, ok := decodeWSInbound([]byte(raw))
		if !ok {
			t.Fatalf("decodeWSInbound(%s) failed unexpectedly", raw)
		}
		if msg.QuestionIndex != 0 || msg.Choice != -1 {
			t.Fatalf("decodeWSInbound(%s) got q=%d choice=%d, want q=0 choice=-1", raw, msg.QuestionIndex, msg.Choice)
		}
	}

	// Valid MCQ choice 0 decodes cleanly.
	mcq, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`))
	if !ok || mcq.QuestionIndex != 0 || mcq.Choice != 0 {
		t.Fatalf("valid MCQ decode mismatch: ok=%v msg=%+v", ok, mcq)
	}

	// Non-PLAYER_ANSWER host command remains compatible when question_index/choice are omitted.
	hostNext, ok := decodeWSInbound([]byte(`{"type":"HOST_NEXT"}`))
	if !ok || hostNext.Type != "HOST_NEXT" {
		t.Fatalf("HOST_NEXT decode mismatch: ok=%v msg=%+v", ok, hostNext)
	}
}

func TestWSPlayerAnswerMalformedAndOversizedRace(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Payload Bounds",
		DefaultTimeSec: 30,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 30},
			{Index: 1, Type: sheets.QuestionTypeText, Prompt: "Q1", AcceptedAnswers: []string{"Paris"}, TimeSec: 30},
		},
	}

	hub := game.NewHub(5*time.Minute, 10)
	defer hub.Close()
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("test-payload-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	var limit int32 = 32
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	host := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	defer host.close()
	host.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	p1, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer p1: %v", err)
	}
	p2, err := room.JoinPlayer(ctx, "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}
	c1 := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, p1.ID)), nil)
	defer c1.close()
	c2 := dialWSTestClient(t, ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, p2.ID)), nil)
	defer c2.close()
	c1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "p1 lobby")
	c2.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "p2 lobby")

	// Start MCQ question Q0.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_GOTO","question_index":0}`)); err != nil {
		t.Fatalf("HOST_GOTO Q0: %v", err)
	}
	c1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "p1 Q0")
	c2.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 0 }, "p2 Q0")

	// Binary frame carrying valid answer JSON must be ignored.
	if err := c1.conn.Write(ctx, websocket.MessageBinary, []byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`)); err != nil {
		t.Fatalf("binary answer write: %v", err)
	}
	// Missing question_index must be dropped without answering option A.
	if err := c1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","choice":0}`)); err != nil {
		t.Fatalf("missing question_index write: %v", err)
	}
	// Missing choice on MCQ must return invalid_choice (not accept option A).
	if err := c1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":0}`)); err != nil {
		t.Fatalf("missing choice write: %v", err)
	}
	ack := c1.waitAck(t, ctx)
	if ack.Accepted || ack.Reason != "invalid_choice" {
		t.Fatalf("missing choice on MCQ ack = %+v, want rejected invalid_choice", ack)
	}

	// Null choice and wrong-type text-only payload on MCQ must also reject as invalid_choice.
	for _, raw := range []string{
		`{"type":"PLAYER_ANSWER","question_index":0,"choice":null}`,
		`{"type":"PLAYER_ANSWER","question_index":0,"text":"wrong-kind"}`,
	} {
		if err := c1.conn.Write(ctx, websocket.MessageText, []byte(raw)); err != nil {
			t.Fatalf("write %s: %v", raw, err)
		}
		ack = c1.waitAck(t, ctx)
		if ack.Accepted || ack.Reason != "invalid_choice" {
			t.Fatalf("%s ack = %+v, want rejected invalid_choice", raw, ack)
		}
	}

	// Advance to open-ended Q1 and verify control-char rejection and oversized valid UTF-8 clamping.
	if err := host.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"HOST_GOTO","question_index":1}`)); err != nil {
		t.Fatalf("HOST_GOTO Q1: %v", err)
	}
	c1.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 1 }, "p1 Q1")
	c2.waitSync(t, ctx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseQuestionActive && m.QuestionIndex == 1 }, "p2 Q1")

	// Concurrent malformed bursts alongside valid clamped answer.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			_ = c2.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":1,"text":"\u0000\u0007\u001b"}`))
		}
	}()

	if err := c1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":1,"text":"\u0000\u0007\u001b"}`)); err != nil {
		t.Fatalf("control chars write: %v", err)
	}
	ctrlAck := c1.waitAck(t, ctx)
	if ctrlAck.Accepted || ctrlAck.Reason != "empty_answer" || ctrlAck.Text != "" {
		t.Fatalf("control chars ack = %+v, want rejected empty_answer", ctrlAck)
	}

	longText := strings.Repeat("Z", 1800)
	if err := c1.conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","question_index":1,"text":"`+longText+`"}`)); err != nil {
		t.Fatalf("long answer write: %v", err)
	}
	longAck := c1.waitAck(t, ctx)
	if !longAck.Accepted || len(longAck.Text) != 120 {
		t.Fatalf("long answer ack = %+v, want accepted and clamped to 120 bytes", longAck)
	}
	wg.Wait()
}
