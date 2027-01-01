package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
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
)

func waitGoroutinesSettled(t *testing.T, baseline int, tolerance int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+tolerance {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutine leak detected: baseline=%d final=%d (tolerance=%d)", baseline, runtime.NumGoroutine(), tolerance)
		}
		runtime.Gosched()
	}
}

// TestVoiceStaleEpochControlFramesAreFenced verifies that when an upstream reader
// goroutine has been superseded by Stop() or a newer Speak(), trailing error,
// goAway, interrupted, and turnComplete payloads from the old epoch are dropped
// without leaking control frames or corrupting the active epoch's state.
func TestVoiceStaleEpochControlFramesAreFenced(t *testing.T) {
	cases := []struct {
		name    string
		payload string
	}{
		{name: "error", payload: `{"error":{"code":500,"message":"stale failure"}}`},
		{name: "goAway", payload: `{"goAway":{"timeLeft":"1s"}}`},
		{name: "interrupted", payload: `{"serverContent":{"interrupted":true}}`},
		{name: "turnComplete", payload: `{"serverContent":{"turnComplete":true}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			readyCh := make(chan struct{})
			releaseCh := make(chan struct{})

			mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close(websocket.StatusNormalClosure, "")
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
				close(readyCh)
				<-releaseCh
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(tc.payload))
				for {
					if _, _, err := conn.Read(r.Context()); err != nil {
						return
					}
				}
			}))
			defer mockGemini.Close()

			// Run readUpstreamLoop directly against a real WS conn whose epoch has been
			// superseded before the stale control payload is processed.
			wsURL := "ws" + strings.TrimPrefix(mockGemini.URL, "http")
			ctrlCh := make(chan outFrame, 32)
			audioCh := make(chan outFrame, 32)
			writerDone := make(chan struct{})
			defer close(writerDone)

			b := newUpstreamBridge(Config{
				APIKey:              "test-key",
				Endpoint:            wsURL,
				Model:               DefaultModel,
				Voice:               DefaultVoice,
				IdleUpstreamTimeout: 3 * time.Second,
			}, ctrlCh, audioCh, writerDone)
			defer b.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()

			conn, err := b.dialAndSetup(ctx, "en", DefaultVoice, "")
			if err != nil {
				t.Fatalf("dialAndSetup: %v", err)
			}
			// Drain STATUS: connected emitted during dialAndSetup.
			for len(ctrlCh) > 0 {
				<-ctrlCh
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"clientContent":{}}`)); err != nil {
				_ = conn.CloseNow()
				t.Fatalf("write turn: %v", err)
			}
			<-readyCh

			// Advance epoch as if Stop() / a new Speak() superseded this connection.
			const staleEpoch uint64 = 1
			b.mu.Lock()
			b.epoch = staleEpoch + 1
			b.conn = nil
			b.turnActive = true
			b.transitionLocked(StateSpeaking)
			b.mu.Unlock()

			b.wg.Add(1)
			go b.readUpstreamLoop(conn, staleEpoch)

			// Deliver the stale control payload while the reader loop is active.
			close(releaseCh)
			b.wg.Wait()
			_ = conn.CloseNow()

			if got := len(ctrlCh); got != 0 {
				var leaked []string
				for len(ctrlCh) > 0 {
					leaked = append(leaked, string((<-ctrlCh).data))
				}
				t.Fatalf("stale %s frame leaked into ctrlCh: %v", tc.name, leaked)
			}
			if b.State() != StateSpeaking {
				t.Fatalf("stale %s mutated current epoch state to %s, want %s", tc.name, b.State(), StateSpeaking)
			}
			if m := b.Metrics(); m.StaleFramesDropped == 0 {
				t.Fatalf("expected StaleFramesDropped > 0 for stale %s, got %+v", tc.name, m)
			}
		})
	}
}

// TestVoiceConcurrentCanReuseWriteFailureDoesNotClobberNewTurn verifies that when a
// reused upstream connection fails to write after another turn or Stop() superseded it,
// the failing Speak() returns context.Canceled without tearing down the newer turn or
// dialing a duplicate upstream connection.
func TestVoiceConcurrentCanReuseWriteFailureDoesNotClobberNewTurn(t *testing.T) {
	var connCount atomic.Int32
	freshPCM := []byte{0x12, 0x34, 0x56, 0x78}

	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		myNum := connCount.Add(1)
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		msg := map[string]any{
			"serverContent": map[string]any{
				"modelTurn": map[string]any{
					"parts": []map[string]any{
						{"inlineData": map[string]any{"mimeType": "audio/pcm;rate=24000", "data": base64.StdEncoding.EncodeToString(freshPCM)}},
					},
				},
				"turnComplete": true,
			},
		}
		raw, _ := json.Marshal(msg)
		if myNum == 1 {
			// Immediately respond with turnComplete so the bridge keeps conn1 idle for reuse.
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		} else {
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
		}
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer mockGemini.Close()

	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 64)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:   "test-key",
		Endpoint: "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		Model:    DefaultModel,
		Voice:    DefaultVoice,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Turn 1 establishes conn1 and waits for turnComplete so conn1 becomes reusable.
	if err := b.Speak(ctx, "en", DefaultVoice, "first", 0, 1); err != nil {
		t.Fatalf("Speak 1: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		b.mu.Lock()
		reusable := b.conn != nil && !b.turnActive
		b.mu.Unlock()
		if reusable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for conn1 to become idle/reusable")
		}
		runtime.Gosched()
	}

	// Capture conn1 and close it locally while a fresh turn2 supersedes it concurrently.
	// Using Speak on a closed-by-us conn1 in parallel with Stop+Speak2 stresses the
	// canReuse write-failure path.
	b.mu.Lock()
	conn1 := b.conn
	b.mu.Unlock()
	if conn1 == nil {
		t.Fatal("expected reusable conn1")
	}
	_ = conn1.CloseNow()

	// Rapidly call Speak (which sees broken conn1) and Stop/Speak across goroutines.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = b.Speak(ctx, "en", DefaultVoice, "stale-reuse", 0, 2)
	}()
	go func() {
		defer wg.Done()
		runtime.Gosched()
		errs[1] = b.Speak(ctx, "en", DefaultVoice, "fresh-turn", 1, 3)
	}()
	wg.Wait()

	// At least one Speak must succeed and zero invalid transitions may occur.
	if errs[0] != nil && errs[1] != nil {
		t.Fatalf("both concurrent Speak calls failed: err0=%v err1=%v", errs[0], errs[1])
	}
	for i, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected error from Speak[%d]: %v", i, err)
		}
	}
	if m := b.Metrics(); m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions, got %d (history=%+v)", m.InvalidTransitions, b.Transitions())
	}

	// Closing must complete cleanly and leave bridge closed.
	b.Close()
	if b.State() != StateClosed {
		t.Fatalf("state after Close = %s, want %s", b.State(), StateClosed)
	}
}

// TestVoiceNewConnWriteSupersededReturnsCanceled deterministically parks Speak
// after registering b.conn and before calling newConn.Write, then supersedes it
// with Stop() or Close() to ensure the failing write returns context.Canceled
// (or "voice bridge closed") instead of wrapping a closed-connection error.
func TestVoiceNewConnWriteSupersededReturnsCanceled(t *testing.T) {
	t.Run("Stop", func(t *testing.T) {
		mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
			}
		}))
		defer mockGemini.Close()

		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 16)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{
			APIKey:   "test-key",
			Endpoint: "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
			Model:    DefaultModel,
			Voice:    DefaultVoice,
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		// Fill ctrlCh so Speak blocks in emitSpeakingStartForEpoch right after
		// registering b.conn and before calling newConn.Write.
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILLER"}`)}

		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(ctx, "en", DefaultVoice, "turn-1", 0, 1)
		}()

		// Drain "connecting" and "connected" status frames, leaving ctrlCh full for SPEAKING_START.
		for range 2 {
			select {
			case <-ctrlCh:
			case <-ctx.Done():
				t.Fatal("timed out draining initial status frames")
			}
		}

		// Wait until Speak has published b.conn and entered StateSpeaking.
		deadline := time.Now().Add(2 * time.Second)
		for {
			b.mu.Lock()
			ready := b.conn != nil && b.turnActive
			b.mu.Unlock()
			if ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for Speak to register newConn")
			}
			runtime.Gosched()
		}

		// Supersede the turn while Speak is between b.mu.Unlock() and newConn.Write().
		// Stop() bumps epoch (unblocking emitSpeakingStartForEpoch), cancels dialCtx,
		// and closes newConn immediately; run it concurrently because Stop() also
		// enqueues an unscoped INTERRUPTED frame onto ctrlCh.
		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			b.Stop()
		}()

		select {
		case err := <-errCh:
			if err != context.Canceled {
				<-ctrlCh
				<-stopDone
				t.Fatalf("Speak error when superseded by Stop = %v, want exact context.Canceled", err)
			}
		case <-ctx.Done():
			<-ctrlCh
			<-stopDone
			t.Fatal("timed out waiting for superseded Speak to return")
		}
		<-ctrlCh
		<-stopDone
		if m := b.Metrics(); m.InvalidTransitions != 0 {
			t.Fatalf("expected 0 invalid transitions, got %d (history=%+v)", m.InvalidTransitions, b.Transitions())
		}
		if b.State() == StateError {
			t.Fatalf("superseded Speak must not leave bridge in StateError")
		}
	})

	t.Run("Close", func(t *testing.T) {
		mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
			}
		}))
		defer mockGemini.Close()

		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 16)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{
			APIKey:   "test-key",
			Endpoint: "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
			Model:    DefaultModel,
			Voice:    DefaultVoice,
		}, ctrlCh, audioCh, writerDone)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILLER"}`)}

		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(ctx, "en", DefaultVoice, "turn-1", 0, 1)
		}()

		for range 2 {
			select {
			case <-ctrlCh:
			case <-ctx.Done():
				t.Fatal("timed out draining initial status frames")
			}
		}

		deadline := time.Now().Add(2 * time.Second)
		for {
			b.mu.Lock()
			ready := b.conn != nil && b.turnActive
			b.mu.Unlock()
			if ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for Speak to register newConn")
			}
			runtime.Gosched()
		}

		b.Close()

		select {
		case err := <-errCh:
			if err == nil || err.Error() != "voice bridge closed" {
				t.Fatalf("Speak error when superseded by Close = %v, want %q", err, "voice bridge closed")
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for closed Speak to return")
		}
		if b.State() != StateClosed {
			t.Fatalf("state after Close = %s, want %s", b.State(), StateClosed)
		}
	})
}

// TestVoiceConcurrentSpeakStopCloseRace hammers a single upstreamBridge directly from
// multiple goroutines invoking Speak, Stop, stale/current audio sends, Metrics, and
// Transitions, then closes the bridge and asserts terminal Closed invariants and
// zero goroutine leaks.
func TestVoiceConcurrentSpeakStopCloseRace(t *testing.T) {
	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			_, _, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			pcm := base64.StdEncoding.EncodeToString([]byte{0x01, 0x02, 0x03, 0x04})
			msg := fmt.Sprintf(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"%s"}}]},"turnComplete":true}}`, pcm)
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(msg)); err != nil {
				return
			}
		}
	}))
	defer mockGemini.Close()

	runtime.GC()
	baseline := runtime.NumGoroutine()

	ctrlCh := make(chan outFrame, 256)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-ctrlCh:
			case <-audioCh:
			case <-writerDone:
				return
			}
		}
	}()

	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		Model:                DefaultModel,
		Voice:                DefaultVoice,
		MaxReconnectAttempts: 1,
		ReconnectBaseBackoff: 5 * time.Millisecond,
		ReconnectMaxBackoff:  10 * time.Millisecond,
	}, ctrlCh, audioCh, writerDone)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	const workers = 10
	const iters = 8
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				switch (id + i) % 5 {
				case 0, 1:
					_ = b.Speak(ctx, "en", DefaultVoice, fmt.Sprintf("w%d-i%d", id, i), i%2, int64(id*100+i+1))
				case 2:
					b.Stop()
				case 3:
					b.sendBinaryForEpoch([]byte{byte(id), byte(i)}, uint64(i))
				case 4:
					_ = b.Metrics()
					_ = b.Transitions()
				}
			}
		}(w)
	}
	wg.Wait()

	b.Close()
	close(writerDone)
	<-drainDone

	m := b.Metrics()
	if !m.Closed || m.State != StateClosed {
		t.Fatalf("expected closed terminal state, got %+v", m)
	}
	if m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions, got %d (history=%+v)", m.InvalidTransitions, b.Transitions())
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected audioCh empty after Close, got len=%d", len(audioCh))
	}

	// Verify no goroutines leaked from upstream reader loops or Speak calls.
	mockGemini.Close()
	waitGoroutinesSettled(t, baseline, 4, 2*time.Second)
}

// TestVoiceFullDuplexBargeInStormAndReconnectStress exercises /ws/voice end-to-end
// with transient upstream 503 reconnects (using session resumption), rapid mid-stream
// barge-ins with odd-byte PCM chunks, STOP frames, SPEAK_REVEAL, and host WebSocket
// disconnect + reconnect. Asserts epoch fencing on PCM payloads and zero goroutine leaks.
func TestVoiceFullDuplexBargeInStormAndReconnectStress(t *testing.T) {
	var dialNum atomic.Int32

	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dialNum.Add(1)
		// Inject a transient outage on the 2nd dial to force retry/reconnect path.
		if n == 2 {
			http.Error(w, "temporary upstream blip", http.StatusServiceUnavailable)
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
			// Tag each turn's PCM with its question marker so we verify no stale PCM leaks
			// after the final turn's SPEAKING_START.
			marker := byte(0xA0)
			if strings.Contains(string(turnRaw), "42") {
				marker = 0xF1
			} else if strings.Contains(string(turnRaw), "Question Two") {
				marker = 0xB2
			}
			// Send odd-length PCM chunks to exercise carry-byte alignment under barge-in.
			chunk1 := base64.StdEncoding.EncodeToString([]byte{marker, marker, marker})
			chunk2 := base64.StdEncoding.EncodeToString([]byte{marker})
			m1 := fmt.Sprintf(`{"sessionResumptionUpdate":{"newHandle":"rh-%d"},"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"%s"}}]},"outputTranscription":{"text":"partial"}}}`, n, chunk1)
			m2 := fmt.Sprintf(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm;rate=24000","data":"%s"}}]},"turnComplete":true}}`, chunk2)
			if err := conn.Write(r.Context(), websocket.MessageText, []byte(m1)); err != nil {
				return
			}
			if marker == 0xF1 {
				if err := conn.Write(r.Context(), websocket.MessageText, []byte(m2)); err != nil {
					return
				}
			}
		}
	}))
	defer mockGemini.Close()

	signer, err := auth.NewSigner("stress-voice-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	quiz := &sheets.QuizSpec{
		SheetID:        "barge-stress",
		Title:          "Barge Stress",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Question One", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Question Two", Options: []string{"C", "D"}, CorrectIndex: 1, TimeSec: 15},
			{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Final Reveal", CorrectAnswer: "42", TimeSec: 15},
		},
	}
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	// Reveal question 2 so SPEAK_REVEAL is allowed.
	hostDummy := &game.ClientConn{ID: "h-setup", IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 32)}
	if !room.Register(hostDummy) {
		t.Fatal("register dummy host")
	}
	room.SendInbound(game.InboundMsg{Type: "HOST_GOTO", IsHost: true, QuestionIndex: 2})
	room.SendInbound(game.InboundMsg{Type: "HOST_NEXT", IsHost: true})
	deadline := time.Now().Add(2 * time.Second)
	for {
		snap, err := room.QuestionSnapshot(context.Background(), 2)
		if err == nil && snap.Revealed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for question 2 reveal")
		}
		runtime.Gosched()
	}
	room.Unregister(hostDummy)

	runtime.GC()
	baseline := runtime.NumGoroutine()

	svc := NewService(Config{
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
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws/voice", svc.HandleWS(hub, signer))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/voice?room=" + room.Code + "&token=" + signer.SignHost(room.Code)

	// Session 1: fire rapid barge-in burst + STOP, then abruptly disconnect.
	c1, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	burst := []string{
		`{"type":"SPEAK_QUESTION","question_index":0,"lang":"en","request_id":1}`,
		`{"type":"SPEAK_QUESTION","question_index":1,"lang":"en","request_id":2}`,
		`{"type":"STOP"}`,
		`{"type":"SPEAK_QUESTION","question_index":0,"lang":"fr","request_id":3}`,
		`{"type":"STOP"}`,
		`{"type":"PING"}`,
	}
	for _, cmd := range burst {
		if err := c1.Write(ctx, websocket.MessageText, []byte(cmd)); err != nil {
			t.Fatalf("c1 write %s: %v", cmd, err)
		}
	}
	// Close session 1 abruptly to simulate host drop mid-narration.
	_ = c1.CloseNow()

	// Session 2: host reconnects and triggers SPEAK_REVEAL on Q2; verify clean fresh PCM.
	c2, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	if err := c2.Write(ctx, websocket.MessageText, []byte(`{"type":"SPEAK_REVEAL","question_index":2,"lang":"en","request_id":99}`)); err != nil {
		t.Fatalf("c2 write reveal: %v", err)
	}

	wantPCM := []byte{0xF1, 0xF1, 0xF1, 0xF1}
	var (
		gotStart99    bool
		gotComplete99 bool
		finalPCM      []byte
	)
	for !(gotStart99 && gotComplete99 && len(finalPCM) >= len(wantPCM)) {
		mType, data, err := c2.Read(ctx)
		if err != nil {
			t.Fatalf("c2 read: %v", err)
		}
		if mType == websocket.MessageBinary {
			if len(data)%2 != 0 {
				t.Fatalf("received odd-length PCM16 frame: len=%d", len(data))
			}
			if gotStart99 {
				for _, b := range data {
					if b != 0xF1 {
						t.Fatalf("leaked stale PCM byte 0x%02x after SPEAKING_START(99)", b)
					}
				}
				finalPCM = append(finalPCM, data...)
			}
			continue
		}
		var ev map[string]any
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		if ev["type"] == "SPEAKING_START" && ev["request_id"] == float64(99) {
			gotStart99 = true
		} else if ev["type"] == "TURN_COMPLETE" && gotStart99 {
			gotComplete99 = true
		} else if ev["type"] == "ERROR" {
			t.Fatalf("unexpected voice ERROR on session 2: %v", ev)
		}
	}
	_ = c2.Close(websocket.StatusNormalClosure, "done")

	if !bytes.Equal(finalPCM, wantPCM) {
		t.Fatalf("final reveal PCM = %x, want %x", finalPCM, wantPCM)
	}

	svc.Close()
	mockGemini.Close()
	srv.Close()
	waitGoroutinesSettled(t, baseline, 4, 2*time.Second)
}
