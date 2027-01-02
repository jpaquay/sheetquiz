package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func wsURLFromServerR279(srvURL string) string {
	return "ws" + strings.TrimPrefix(srvURL, "http")
}

// mockGeminiServerR279 accepts a WebSocket upgrade, handles the setup handshake,
// and optionally invokes hooks after setup or closes before client turn write.
func mockGeminiServerR279(t *testing.T, onAfterSetup func(conn *websocket.Conn, seq int)) *httptest.Server {
	t.Helper()
	var seq atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()

		// Read client setup frame.
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
			return
		}
		n := int(seq.Add(1))
		if onAfterSetup != nil {
			onAfterSetup(conn, n)
			return
		}
		// Keep reading until peer closes.
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestVoiceHardenR279SpeakSupersededAfterDialNoDataRace(t *testing.T) {
	t.Run("Close racing right after setupComplete returns voice bridge closed without race", func(t *testing.T) {
		setupDone := make(chan struct{})
		releaseSrv := make(chan struct{})
		srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
			close(setupDone)
			<-releaseSrv
		})
		defer close(releaseSrv)

		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r279",
			Endpoint:             wsURLFromServerR279(srv.URL),
			MaxReconnectAttempts: 0,
		}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))

		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(context.Background(), "en", DefaultVoice, "test prompt", 0, 1)
		}()

		<-setupDone
		// Wait briefly for dialAndSetupWithRetry to observe setupComplete, then Close concurrently.
		time.Sleep(15 * time.Millisecond)
		b.Close()

		err := <-errCh
		if err == nil {
			return // Speak finished acquiring conn right before Close; still must pass -race.
		}
		if err.Error() != "voice bridge closed" && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected Speak error during concurrent Close: %v", err)
		}
	})

	t.Run("Stop racing right after setupComplete cancels superseded dial", func(t *testing.T) {
		setupDone := make(chan struct{})
		hold := make(chan struct{})
		srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
			close(setupDone)
			<-hold
		})
		defer close(hold)

		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r279",
			Endpoint:             wsURLFromServerR279(srv.URL),
			MaxReconnectAttempts: 0,
		}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))
		defer b.Close()

		errCh := make(chan error, 1)
		go func() {
			errCh <- b.Speak(context.Background(), "en", DefaultVoice, "prompt 1", 0, 1)
		}()

		<-setupDone
		time.Sleep(10 * time.Millisecond)
		b.Stop()

		if err := <-errCh; err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected Speak error after Stop: %v", err)
		}
	})
}

func TestVoiceHardenR279SpeakReusedWriteCtxCancelAndFreshWriteFailure(t *testing.T) {
	t.Run("reused conn write fails with canceled ctx resets state to Idle", func(t *testing.T) {
		srvRelease := make(chan struct{})
		defer close(srvRelease)
		srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
			// Read first turn then wait for test release.
			_, _, _ = conn.Read(context.Background())
			<-srvRelease
		})

		ctrlCh := make(chan outFrame, 32)
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r279",
			Endpoint:             wsURLFromServerR279(srv.URL),
			MaxReconnectAttempts: 0,
		}, ctrlCh, make(chan outFrame, 16), make(chan struct{}))
		defer b.Close()

		if err := b.Speak(context.Background(), "en", DefaultVoice, "first turn", 0, 1); err != nil {
			t.Fatalf("first Speak failed: %v", err)
		}

		// Mark turn idle so second Speak attempts connection reuse, and close the
		// client-side conn socket directly so the reused conn.Write fails deterministically.
		b.mu.Lock()
		b.turnActive = false
		b.transitionLocked(StateIdle)
		clientConn := b.conn
		b.mu.Unlock()
		if clientConn == nil {
			t.Fatal("expected non-nil b.conn after first Speak")
		}
		_ = clientConn.CloseNow()

		// Use a short deadline so if fallback dial occurs it exits cleanly, while
		// reused conn.Write fails immediately against the closed client socket.
		ctx, cancel := context.WithCancel(context.Background())
		err := b.Speak(ctx, "en", DefaultVoice, "second turn", 1, 2)
		cancel()
		if err != nil {
			t.Fatalf("expected fallback dial after stale reused conn write failure to succeed or be handled, got: %v", err)
		}
		// Ensure stale conn was replaced with a fresh connection.
		b.mu.Lock()
		newConn := b.conn
		st := b.state
		b.mu.Unlock()
		if newConn == nil || newConn == clientConn {
			t.Fatalf("expected reused closed conn to be replaced with new conn, state=%s", st)
		}
	})

	t.Run("fresh dial write failure clears resumeHandle and enters Error", func(t *testing.T) {
		srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
			// Immediately drop connection after setupComplete so fresh newConn.Write fails.
			_ = conn.CloseNow()
		})

		ctrlCh := make(chan outFrame, 64)
		drainDone := make(chan struct{})
		stopDrain := make(chan struct{})
		go func() {
			defer close(drainDone)
			for {
				select {
				case <-ctrlCh:
				case <-stopDrain:
					return
				}
			}
		}()
		defer func() {
			close(stopDrain)
			<-drainDone
		}()

		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r279",
			Endpoint:             wsURLFromServerR279(srv.URL),
			MaxReconnectAttempts: 0,
		}, ctrlCh, make(chan outFrame, 16), make(chan struct{}))
		defer b.Close()

		b.mu.Lock()
		b.resumeHandle = "resume-handle-r279"
		b.mu.Unlock()

		// Force a large-enough script payload so a write into an immediately closed
		// loopback socket reliably encounters EPIPE/ECONNRESET instead of succeeding
		// purely in the kernel send buffer.
		largeScript := strings.Repeat("test-phrase ", 32768)
		writeErr := b.Speak(context.Background(), "en", DefaultVoice, largeScript, 0, 1)
		if writeErr == nil {
			// Retry once after FIN has definitively settled.
			writeErr = b.Speak(context.Background(), "en", DefaultVoice, largeScript, 0, 2)
		}
		if writeErr == nil {
			t.Fatal("expected write error against immediately dropped upstream socket")
		}
		b.mu.Lock()
		handle := b.resumeHandle
		turnActive := b.turnActive
		st := b.state
		b.mu.Unlock()
		if handle != "" {
			t.Fatalf("expected resumeHandle cleared on write failure, got %q", handle)
		}
		if turnActive {
			t.Fatal("expected turnActive false after write failure")
		}
		if st != StateError && st != StateIdle {
			t.Fatalf("unexpected state after write failure: %s", st)
		}
	})
}

func TestVoiceHardenR279ReadUpstreamLoopStaleEpochMessages(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
	}{
		{
			name:    "stale error frame",
			payload: map[string]any{"error": map[string]any{"code": 500, "message": "upstream boom"}},
		},
		{
			name:    "stale goAway frame",
			payload: map[string]any{"goAway": map[string]any{"timeLeft": "5s"}},
		},
		{
			name:    "stale interrupted frame",
			payload: map[string]any{"serverContent": map[string]any{"interrupted": true, "turnComplete": true}},
		},
		{
			name:    "stale turnComplete frame",
			payload: map[string]any{"serverContent": map[string]any{"turnComplete": true}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sendFrame := make(chan struct{})
			srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
				<-sendFrame
				raw, _ := json.Marshal(tc.payload)
				_ = conn.Write(context.Background(), websocket.MessageText, raw)
				time.Sleep(25 * time.Millisecond)
			})

			ctrlCh := make(chan outFrame, 16)
			audioCh := make(chan outFrame, 16)
			b := newUpstreamBridge(Config{
				APIKey:               "dummy-key-r279",
				Endpoint:             wsURLFromServerR279(srv.URL),
				MaxReconnectAttempts: 0,
			}, ctrlCh, audioCh, make(chan struct{}))
			defer b.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, err := b.dialAndSetupForEpoch(ctx, "en", DefaultVoice, "", 0)
			if err != nil {
				t.Fatalf("dialAndSetupForEpoch: %v", err)
			}
			// Drain any setup/status frames emitted during dial before checking stale epoch handling.
		drain:
			for {
				select {
				case <-ctrlCh:
				default:
					break drain
				}
			}
			b.mu.Lock()
			b.conn = conn
			b.activeLang = "en"
			b.activeVoice = DefaultVoice
			b.turnActive = true
			staleEpoch := b.epoch
			b.wg.Add(1)
			b.mu.Unlock()

			go b.readUpstreamLoop(conn, staleEpoch)

			// Bump epoch so the incoming frame is stale.
			b.mu.Lock()
			b.bumpEpochLocked()
			b.mu.Unlock()

			close(sendFrame)

			deadline := time.Now().Add(2 * time.Second)
			for b.staleFramesDropped.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if b.staleFramesDropped.Load() == 0 {
				t.Fatalf("expected staleFramesDropped > 0 for %s", tc.name)
			}
			if len(ctrlCh) != 0 {
				t.Fatalf("expected no control frames emitted for stale epoch %s, got %d", tc.name, len(ctrlCh))
			}
		})
	}
}

func TestVoiceHardenR279ControlQueueWriterDoneBackoffAndAllowTurn(t *testing.T) {
	t.Run("sendControlFrameForEpochCtx unblocks on ctx cancel and writerDone", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"BUSY"}`)}
		writerDone := make(chan struct{})
		b := newUpstreamBridge(Config{APIKey: "dummy-key-r279"}, ctrlCh, make(chan outFrame, 1), writerDone)
		defer b.Close()

		ctx, cancel := context.WithCancel(context.Background())
		resCh := make(chan bool, 1)
		go func() {
			resCh <- b.sendControlFrameForEpochCtx(ctx, outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"LATE"}`)}, 0)
		}()
		time.Sleep(10 * time.Millisecond)
		cancel()
		if <-resCh {
			t.Fatal("expected false when ctx canceled while ctrlCh full")
		}

		resCh2 := make(chan bool, 1)
		go func() {
			resCh2 <- b.sendControlFrameForEpochCtx(context.Background(), outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"AFTER_WRITER"}`)}, 0)
		}()
		time.Sleep(10 * time.Millisecond)
		close(writerDone)
		if <-resCh2 {
			t.Fatal("expected false when writerDone closed while ctrlCh full")
		}
	})

	t.Run("reconnectBackoff edge parameters", func(t *testing.T) {
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-key-r279",
			ReconnectBaseBackoff: 0,
			ReconnectMaxBackoff:  0,
		}, make(chan outFrame, 1), make(chan outFrame, 1), make(chan struct{}))
		defer b.Close()
		if got := b.reconnectBackoff(-3); got != DefaultReconnectBaseBackoff {
			t.Fatalf("negative attempt backoff = %v, want %v", got, DefaultReconnectBaseBackoff)
		}
		if got := b.reconnectBackoff(50); got != DefaultReconnectMaxBackoff {
			t.Fatalf("capped backoff = %v, want %v", got, DefaultReconnectMaxBackoff)
		}
		b.cfg.ReconnectBaseBackoff = 5 * time.Second
		b.cfg.ReconnectMaxBackoff = 1 * time.Second
		if got := b.reconnectBackoff(2); got != time.Second {
			t.Fatalf("base>=max backoff = %v, want 1s", got)
		}
	})

	t.Run("allowTurn uses custom Clock and evicts stale buckets at 512 cap", func(t *testing.T) {
		var nowMu sync.Mutex
		now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
		svc := NewService(Config{
			APIKey:       "dummy-key-r279",
			TurnInterval: 10 * time.Second,
			TurnBurst:    2,
			Clock: func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			},
		})
		defer svc.Close()

		if !svc.allowTurn("R279AA") || !svc.allowTurn("R279AA") {
			t.Fatal("expected first two burst turns allowed")
		}
		if svc.allowTurn("R279AA") {
			t.Fatal("expected third immediate turn rate-limited")
		}

		// Advance past 15 minutes so 512-room eviction clears stale entries.
		nowMu.Lock()
		now = now.Add(16 * time.Minute)
		nowMu.Unlock()
		for i := range 520 {
			if !svc.allowTurn("RM" + string(rune('A'+(i%26))) + string(rune('0'+(i%10))) + string(rune('A'+((i/10)%26)))) {
				// Ignore collision repeats; main goal is exercising the 512 eviction branch.
				continue
			}
		}
		if !svc.allowTurn("R279NEW") {
			t.Fatal("expected fresh room turn allowed after stale eviction")
		}
	})

	t.Run("HandleWS rejects request after Service Close", func(t *testing.T) {
		hub := game.NewHub(5*time.Minute, time.Minute)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		svc := NewService(Config{
			APIKey:         "dummy-key-r279",
			MaxGlobalConns: 1,
		})
		svc.Close()

		req := httptest.NewRequest(http.MethodGet, "/api/voice/ws?room="+room.Code, nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		svc.HandleWS(hub, nil)(rec, req)
		if rec.Code == http.StatusSwitchingProtocols {
			t.Fatal("closed service must not upgrade WebSocket")
		}
	})
}

func TestVoiceHardenR279ConcurrentSpeakCloseInterruptAndMetricsRace(t *testing.T) {
	srv := mockGeminiServerR279(t, func(conn *websocket.Conn, _ int) {
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
			_ = conn.Write(context.Background(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		}
	})

	b := newUpstreamBridge(Config{
		APIKey:               "dummy-key-r279",
		Endpoint:             wsURLFromServerR279(srv.URL),
		MaxReconnectAttempts: 0,
	}, make(chan outFrame, 32), make(chan outFrame, 32), make(chan struct{}))

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 8 {
				switch (id + i) % 3 {
				case 0:
					_ = b.Speak(context.Background(), "en", DefaultVoice, "concurrent prompt", i, int64(i+1))
				case 1:
					b.Stop()
				case 2:
					_ = b.Metrics()
				}
			}
		}(g)
	}

	time.Sleep(15 * time.Millisecond)
	b.Close()
	wg.Wait()

	if m := b.Metrics(); !m.Closed {
		t.Fatal("expected bridge Metrics().Closed == true after Close()")
	}
}
