package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func r286DrainCtrl(ch chan outFrame) []map[string]any {
	var out []map[string]any
	for {
		select {
		case f := <-ch:
			var m map[string]any
			if err := json.Unmarshal(f.data, &m); err == nil {
				out = append(out, m)
			}
		default:
			return out
		}
	}
}

func TestVoiceHardenR286GoAwayTimeLeftSanitizationAndStaleEpoch(t *testing.T) {
	// Start an offline WS server sending GoAway with control/bidi characters + oversized detail.
	sendCh := make(chan string, 8)
	defer close(sendCh)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := r.Context()
		_, _, err = conn.Read(ctx) // setup
		if err != nil {
			return
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
			return
		}
		_, _, err = conn.Read(ctx) // turn
		if err != nil {
			return
		}
		for {
			select {
			case msg, ok := <-sendCh:
				if !ok {
					return
				}
				if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{
		APIKey:               "stub-key",
		Model:                DefaultModel,
		Voice:                DefaultVoice,
		Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
		IdleUpstreamTimeout:  5 * time.Second,
		MaxReconnectAttempts: -1,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(context.Background(), "en", DefaultVoice, "hello", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}

	dirty := "12s\r\n\u202e\x00" + strings.Repeat("x", 100)
	rawGoAway, _ := json.Marshal(map[string]any{"goAway": map[string]any{"timeLeft": dirty}})
	sendCh <- string(rawGoAway)

	deadline := time.Now().Add(2 * time.Second)
	var gotDetail string
	found := false
	for time.Now().Before(deadline) && !found {
		for _, m := range r286DrainCtrl(ctrlCh) {
			if m["type"] == "STATUS" && m["state"] == "reconnecting" {
				if d, ok := m["detail"].(string); ok {
					gotDetail = d
					found = true
				}
			}
		}
		if !found {
			time.Sleep(5 * time.Millisecond)
		}
	}
	if !found {
		t.Fatal("timed out waiting for sanitized goAway STATUS")
	}
	if len([]rune(gotDetail)) > maxGoAwayTimeLeftRunes {
		t.Fatalf("goAway detail rune len=%d exceeds %d", len([]rune(gotDetail)), maxGoAwayTimeLeftRunes)
	}
	if strings.ContainsAny(gotDetail, "\r\n\x00\u202e") || !strings.HasPrefix(gotDetail, "12s") {
		t.Fatalf("goAway detail not properly sanitized: %q", gotDetail)
	}

	// Verify stale-epoch checks after msg.Error, msg.GoAway, sc.Interrupted, and sc.TurnComplete.
	cases := []struct {
		name    string
		payload string
	}{
		{"error", `{"error":{"code":500,"message":"stale err"}}`},
		{"goAway", `{"goAway":{"timeLeft":"3s"}}`},
		{"interrupted", `{"serverContent":{"interrupted":true}}`},
		{"turnComplete", `{"serverContent":{"turnComplete":true}}`},
	}
	for _, tc := range cases {
		t.Run("stale_"+tc.name, func(t *testing.T) {
			cCh := make(chan outFrame, 8)
			aCh := make(chan outFrame, 8)
			wDone := make(chan struct{})
			peerCh := make(chan string, 2)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				msg := <-peerCh
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(msg))
				time.Sleep(100 * time.Millisecond)
			}))
			defer s.Close()

			br := newUpstreamBridge(Config{APIKey: "stub-key", Endpoint: "ws" + strings.TrimPrefix(s.URL, "http"), IdleUpstreamTimeout: 2 * time.Second}, cCh, aCh, wDone)
			conn, _, err := websocket.Dial(context.Background(), br.cfg.Endpoint, nil)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			br.mu.Lock()
			br.conn = conn
			br.epoch = 1
			br.turnActive = true
			br.state = StateSpeaking
			br.wg.Add(1)
			br.mu.Unlock()

			// Run readUpstreamLoop with mismatched epoch so mid-message stale guard triggers cleanly.
			// First send payload and bump epoch right before loop runs with stale epoch=2 while br.epoch=1.
			peerCh <- tc.payload
			br.readUpstreamLoop(conn, 2)
			if br.Metrics().StaleFramesDropped == 0 {
				t.Fatalf("expected StaleFramesDropped > 0 for %s", tc.name)
			}
			br.Close()
		})
	}
}

func TestVoiceHardenR286SpeakReusedWriteFailSupersededClosedCanceled(t *testing.T) {
	newIdleReuseBridge := func(t *testing.T) (*upstreamBridge, *httptest.Server, chan outFrame) {
		t.Helper()
		var serverConns atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := serverConns.Add(1)
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			ctx := r.Context()
			_, _, err = conn.Read(ctx) // setup
			if err != nil {
				return
			}
			if err := conn.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
				return
			}
			if n == 1 {
				// First turn succeeds, then return turnComplete.
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
				// Keep socket open briefly; caller closes client-side conn to force reused write error.
				time.Sleep(300 * time.Millisecond)
			}
		}))
		ctrlCh := make(chan outFrame, 0) // unbuffered so we can synchronize during emitSpeakingStart
		audioCh := make(chan outFrame, 8)
		writerDone := make(chan struct{})
		b := newUpstreamBridge(Config{
			APIKey:               "stub-key",
			Model:                DefaultModel,
			Voice:                DefaultVoice,
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			IdleUpstreamTimeout:  5 * time.Second,
			MaxReconnectAttempts: -1,
		}, ctrlCh, audioCh, writerDone)
		return b, srv, ctrlCh
	}

	drainOne := func(ch chan outFrame) {
		go func() {
			for {
				select {
				case _, ok := <-ch:
					if !ok {
						return
					}
				}
			}
		}()
	}

	// Subcase 1: reused write fails while b.closed == true.
	t.Run("closed", func(t *testing.T) {
		b, srv, ctrlCh := newIdleReuseBridge(t)
		defer srv.Close()
		defer close(ctrlCh)
		drainOne(ctrlCh)

		if err := b.Speak(context.Background(), "en", DefaultVoice, "turn1", 0, 1); err != nil {
			t.Fatalf("turn1 Speak: %v", err)
		}
		// Wait for turnComplete -> StateIdle while conn stays reusable.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && b.State() != StateIdle {
			time.Sleep(2 * time.Millisecond)
		}
		// Close bridge concurrently with reused Speak; also close underlying conn so Write fails fast.
		b.mu.Lock()
		conn := b.conn
		b.mu.Unlock()
		if conn == nil {
			t.Fatal("expected reusable conn")
		}
		// Force Speak into reused path by closing conn AND closing bridge in parallel.
		_ = conn.CloseNow()
		go func() {
			time.Sleep(1 * time.Millisecond)
			b.Close()
		}()
		err := b.Speak(context.Background(), "en", DefaultVoice, "turn2", 0, 2)
		if err == nil {
			t.Fatal("expected error from reused Speak on closed/dead conn")
		}
		b.Close()
	})

	// Subcase 2: reused write fails with ctx canceled mid-emitSpeakingStart.
	t.Run("ctx_canceled_during_reuse", func(t *testing.T) {
		b, srv, ctrlCh := newIdleReuseBridge(t)
		defer srv.Close()
		defer b.Close()

		// Consume setup statuses + SPEAKING_START for turn 1 manually.
		done := make(chan error, 1)
		go func() {
			done <- b.Speak(context.Background(), "en", DefaultVoice, "turn1", 0, 1)
		}()
		for {
			select {
			case <-ctrlCh:
			case err := <-done:
				if err != nil {
					t.Fatalf("turn1 Speak: %v", err)
				}
				goto turn1Done
			}
		}
	turn1Done:
		// Wait for turnComplete (delivered via unbuffered ctrlCh).
		<-ctrlCh // TURN_COMPLETE
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && b.State() != StateIdle {
			time.Sleep(2 * time.Millisecond)
		}
		// Cancel ctx while Speak is blocked emitting SPEAKING_START on unbuffered ctrlCh.
		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(ctx, "en", DefaultVoice, "turn2", 0, 2)
		}()
		time.Sleep(10 * time.Millisecond)
		cancel()
		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	// Subcase 3: reused write fails when superseded by Stop() (epoch changed) while blocked in SPEAKING_START.
	t.Run("superseded_by_stop_during_reuse", func(t *testing.T) {
		b, srv, ctrlCh := newIdleReuseBridge(t)
		defer srv.Close()
		defer b.Close()

		done := make(chan error, 1)
		go func() {
			done <- b.Speak(context.Background(), "en", DefaultVoice, "turn1", 0, 1)
		}()
		for {
			select {
			case <-ctrlCh:
			case err := <-done:
				if err != nil {
					t.Fatalf("turn1 Speak: %v", err)
				}
				goto readyForStop
			}
		}
	readyForStop:
		<-ctrlCh // TURN_COMPLETE
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && b.State() != StateIdle {
			time.Sleep(2 * time.Millisecond)
		}

		// Block turn2 inside emitSpeakingStart, then call Stop() (closes conn + bumps epoch).
		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(context.Background(), "en", DefaultVoice, "turn2", 0, 2)
		}()
		time.Sleep(10 * time.Millisecond)
		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			b.Stop()
		}()
		// Drain frames until Stop() completes (SPEAKING_START may have unblocked before INTERRUPTED).
		for {
			select {
			case <-ctrlCh:
			case <-stopDone:
				goto stopFinished
			case <-time.After(2 * time.Second):
				t.Fatal("timed out waiting for Stop() to finish during superseded reuse")
			}
		}
	stopFinished:
		select {
		case err := <-errCh:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled on superseded reuse, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for superseded Speak to return")
		}
	})
}

func TestVoiceHardenR286SpeakPostDialSupersededAndSendControlEdges(t *testing.T) {
	// Verify sendControlFrameForEpochCtx returns false when writerDone is closed or ctx is already canceled.
	ctrlCh := make(chan outFrame) // unbuffered, no reader
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "stub-key"}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if b.sendControlFrameForEpochCtx(cCtx, outFrame{msgType: websocket.MessageText, data: []byte(`{}`)}, 1) {
		t.Fatal("expected false for canceled ctx")
	}
	close(writerDone)
	if b.sendControlFrameForEpochCtx(context.Background(), outFrame{msgType: websocket.MessageText, data: []byte(`{}`)}, 1) {
		t.Fatal("expected false when writerDone is closed")
	}

	// Test Speak post-dial supersession: server sends setupComplete, then we cancel ctx right after.
	setupSent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, err = conn.Read(r.Context()) // setup
		if err != nil {
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		close(setupSent)
		time.Sleep(200 * time.Millisecond)
	}))
	defer srv.Close()

	ctrl2 := make(chan outFrame, 8)
	audio2 := make(chan outFrame, 8)
	wDone2 := make(chan struct{})
	b2 := newUpstreamBridge(Config{
		APIKey:               "stub-key",
		Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
		MaxReconnectAttempts: -1,
	}, ctrl2, audio2, wDone2)
	defer b2.Close()

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- b2.Speak(ctx, "en", DefaultVoice, "hi", 0, 1)
	}()
	<-setupSent
	cancel()
	// Either post-dial or write detects cancellation; either way bridge must stay clean and not leak goroutines.
	if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
		// Acceptable if write wrapped context.Canceled.
		if !strings.Contains(err.Error(), "context canceled") {
			t.Fatalf("unexpected Speak error after cancel: %v", err)
		}
	}

	// Test dialAndSetupWithRetry aborts cleanly when epoch is bumped on initial dial failure.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusServiceUnavailable)
	}))
	defer badSrv.Close()
	b3 := newUpstreamBridge(Config{
		APIKey:               "stub-key",
		Endpoint:             "ws" + strings.TrimPrefix(badSrv.URL, "http"),
		MaxReconnectAttempts: 3,
		Sleep: func(ctx context.Context, d time.Duration) error {
			return nil
		},
	}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))
	defer b3.Close()

	b3.mu.Lock()
	b3.epoch = 5
	b3.mu.Unlock()
	if _, err := b3.dialAndSetupWithRetry(context.Background(), "en", DefaultVoice, "", 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on stale startEpoch, got %v", err)
	}
}

func TestVoiceHardenR286ServiceAcquireSlotBeginSessionAndConcurrentCloseRace(t *testing.T) {
	// Direct nil/uninitialized map coverage for acquireSlot, beginSession, and allowTurn.
	var nilSvc *Service
	if nilSvc.beginSession() {
		t.Fatal("nil Service.beginSession must return false")
	}

	s := &Service{
		cfg: Config{
			MaxConnsPerRoom: 2,
			MaxGlobalConns:  4,
			TurnBurst:       2,
			TurnInterval:    time.Second,
		},
		ctx: context.Background(),
	}
	if err := s.acquireSlot("R286A"); err != nil {
		t.Fatalf("acquireSlot with nil roomConns failed: %v", err)
	}
	if !s.allowTurn("R286A") {
		t.Fatal("first allowTurn with nil Clock/roomTurns should pass")
	}
	if !s.beginSession() {
		t.Fatal("open beginSession should return true")
	}
	s.wg.Done()
	s.releaseSlot("R286A")

	// Closed service rejects beginSession.
	s.Close()
	if s.beginSession() {
		t.Fatal("closed Service.beginSession must return false")
	}

	// Concurrent Speak/Stop/allowTurn/Service.Close race stress.
	svc := NewService(Config{
		APIKey:          "stub-key",
		MaxConnsPerRoom: 4,
		MaxGlobalConns:  8,
		TurnBurst:       50,
		TurnInterval:    10 * time.Millisecond,
	})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			code := fmt.Sprintf("R286%d", id)
			for j := 0; j < 15; j++ {
				_ = svc.allowTurn(code)
				if svc.beginSession() {
					svc.wg.Done()
				}
				if err := svc.acquireSlot(code); err == nil {
					svc.releaseSlot(code)
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(2 * time.Millisecond)
		svc.Close()
	}()
	wg.Wait()
}
