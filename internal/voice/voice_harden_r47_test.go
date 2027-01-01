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
)

func TestVoiceHardenR47SendControlFrameBlockedEpochSuperseded(t *testing.T) {
	t.Run("pre_select_epoch_closed_while_ctrl_full", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 4)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		// Fill ctrlCh so sendControlFrameForEpoch takes the non-fast path.
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"BUSY"}`)}

		// Close epochCh while leaving b.epoch equal to frameEpoch so the lock-held check passes
		// and the pre-select <-epochCh branch fires deterministically.
		b.mu.Lock()
		b.epoch = 5
		oldEpochCh := b.epochCh
		close(oldEpochCh)
		b.mu.Unlock()

		if b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"STALE"}`)}, 5) {
			t.Fatal("expected control frame to be dropped when epochCh is already closed")
		}
		b.mu.Lock()
		b.epochCh = nil
		b.mu.Unlock()
		if b.Metrics().StaleFramesDropped != 1 {
			t.Fatalf("expected StaleFramesDropped=1, got %d", b.Metrics().StaleFramesDropped)
		}
	})

	t.Run("blocking_select_epoch_superseded_while_ctrl_full", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 4)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"BUSY"}`)}
		b.mu.Lock()
		b.epoch = 2
		b.mu.Unlock()

		done := make(chan bool, 1)
		go func() {
			done <- b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"WAIT"}`)}, 2)
		}()

		// Give the sender goroutine a brief moment to block on the second select.
		time.Sleep(15 * time.Millisecond)
		b.mu.Lock()
		b.bumpEpochLocked()
		b.mu.Unlock()

		select {
		case ok := <-done:
			if ok {
				t.Fatal("expected blocked control frame send to return false after epoch advance")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("sendControlFrameForEpoch did not unblock after epoch advance")
		}
		if b.Metrics().StaleFramesDropped < 1 {
			t.Fatalf("expected StaleFramesDropped>=1, got %d", b.Metrics().StaleFramesDropped)
		}
	})
}

func TestVoiceHardenR47DialAndSetupWithRetryCanceledAndSuperseded(t *testing.T) {
	t.Run("superseded_after_initial_fail", func(t *testing.T) {
		var attempts atomic.Int32
		var b *upstreamBridge
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			b.mu.Lock()
			b.bumpEpochLocked()
			b.mu.Unlock()
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()

		ctrlCh := make(chan outFrame, 8)
		audioCh := make(chan outFrame, 8)
		writerDone := make(chan struct{})
		defer close(writerDone)
		b = newUpstreamBridge(Config{
			APIKey:               "test-placeholder",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 2,
			ReconnectBaseBackoff: time.Millisecond,
			ReconnectMaxBackoff:  5 * time.Millisecond,
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		b.mu.Lock()
		b.epoch = 1
		b.mu.Unlock()

		_, err := b.dialAndSetupWithRetry(context.Background(), "en", "Puck", "", 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled when superseded after initial fail, got %v", err)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected 1 attempt, got %d", attempts.Load())
		}
	})

	t.Run("ctx_canceled_during_sleep_skips_spurious_resuming_transition", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		ctrlCh := make(chan outFrame, 8)
		audioCh := make(chan outFrame, 8)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{
			APIKey:               "test-placeholder",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 2,
			ReconnectBaseBackoff: time.Millisecond,
			ReconnectMaxBackoff:  5 * time.Millisecond,
			Sleep: func(c context.Context, _ time.Duration) error {
				cancel()
				return nil
			},
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		_, err := b.dialAndSetupWithRetry(ctx, "en", "Puck", "resume-handle-1", 0)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		for _, tr := range b.Transitions() {
			if tr.To == StateResuming {
				t.Fatalf("unexpected spurious StateResuming transition after ctx cancel: %+v", b.Transitions())
			}
		}
	})

	t.Run("superseded_during_retry_dial_returns_canceled", func(t *testing.T) {
		var attempts atomic.Int32
		var b *upstreamBridge
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if attempts.Add(1) == 2 {
				b.mu.Lock()
				b.bumpEpochLocked()
				b.mu.Unlock()
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		ctrlCh := make(chan outFrame, 8)
		audioCh := make(chan outFrame, 8)
		writerDone := make(chan struct{})
		defer close(writerDone)
		b = newUpstreamBridge(Config{
			APIKey:               "test-placeholder",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 3,
			ReconnectBaseBackoff: time.Millisecond,
			ReconnectMaxBackoff:  5 * time.Millisecond,
			Sleep:                func(context.Context, time.Duration) error { return nil },
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		b.mu.Lock()
		b.epoch = 4
		b.mu.Unlock()

		_, err := b.dialAndSetupWithRetry(context.Background(), "en", "Puck", "", 4)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled when superseded on retry, got %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("expected 2 attempts before stopping, got %d", attempts.Load())
		}
	})
}

func TestVoiceHardenR47DialAndSetupRejectsExcessiveNonTextFrames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		// Drain client setup message.
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		for range maxInvalidSetupFrames + 1 {
			if err := c.Write(r.Context(), websocket.MessageBinary, []byte{0x01, 0x02}); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{
		APIKey:   "test-placeholder",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	_, err := b.dialAndSetupForEpoch(context.Background(), "en", "Puck", "", 0)
	if err == nil || !strings.Contains(err.Error(), "too many non-text or malformed frames") {
		t.Fatalf("expected excessive non-text frames error, got %v", err)
	}
	if b.Metrics().MalformedJSONFrames != maxInvalidSetupFrames {
		t.Fatalf("expected MalformedJSONFrames=%d, got %d", maxInvalidSetupFrames, b.Metrics().MalformedJSONFrames)
	}
}

func TestVoiceHardenR47ReadUpstreamLoopStaleFramesFenced(t *testing.T) {
	cases := []struct {
		name    string
		payload map[string]any
	}{
		{"stale_error", map[string]any{"error": map[string]any{"code": 500, "message": "old err", "status": "INTERNAL"}}},
		{"stale_goaway", map[string]any{"goAway": map[string]any{"timeLeft": "5s"}}},
		{"stale_interrupted", map[string]any{"serverContent": map[string]any{"interrupted": true}}},
		{"stale_turn_complete", map[string]any{"serverContent": map[string]any{"turnComplete": true}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.payload)
			if err != nil {
				t.Fatalf("marshal payload: %v", err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.Close(websocket.StatusNormalClosure, "")
				_ = c.Write(r.Context(), websocket.MessageText, raw)
				time.Sleep(50 * time.Millisecond)
			}))
			defer srv.Close()

			ctrlCh := make(chan outFrame, 8)
			audioCh := make(chan outFrame, 8)
			writerDone := make(chan struct{})
			defer close(writerDone)
			b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
			defer b.Close()

			conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
			if err != nil {
				t.Fatalf("dial test ws: %v", err)
			}
			defer conn.CloseNow()

			// Mark a newer epoch active so every frame read from conn is stale.
			b.mu.Lock()
			b.conn = nil
			b.epoch = 9
			b.mu.Unlock()

			b.wg.Add(1)
			b.readUpstreamLoop(conn, 8)

			if b.Metrics().StaleFramesDropped < 1 {
				t.Fatalf("expected StaleFramesDropped>=1 for %s, got %d", tc.name, b.Metrics().StaleFramesDropped)
			}
			if len(ctrlCh) != 0 {
				t.Fatalf("expected no control frames emitted for %s, got %d", tc.name, len(ctrlCh))
			}
		})
	}
}

func TestVoiceHardenR47DefaultSleepAndAllowTurnRefillClamp(t *testing.T) {
	// defaultSleep with nil ctx and positive duration.
	if err := defaultSleep(nil, 2*time.Millisecond); err != nil {
		t.Fatalf("defaultSleep(nil, 2ms) = %v, want nil", err)
	}
	if err := defaultSleep(context.Background(), 2*time.Millisecond); err != nil {
		t.Fatalf("defaultSleep(bg, 2ms) = %v, want nil", err)
	}

	// allowTurn refill must clamp at TurnBurst even after long idle elapsed time.
	s := NewService(Config{
		TurnBurst:    2,
		TurnInterval: 5 * time.Millisecond,
	})
	defer s.Close()

	var wg sync.WaitGroup
	if !s.allowTurn("ROOM1") {
		t.Fatal("first turn should be allowed")
	}
	time.Sleep(30 * time.Millisecond) // plenty to refill past burst=2
	allowed := 0
	for range 3 {
		if s.allowTurn("ROOM1") {
			allowed++
		}
	}
	if allowed != 2 {
		t.Fatalf("expected refill clamped to burst=2, got %d allowed", allowed)
	}

	// Concurrent allowTurn race check.
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.allowTurn("ROOM2")
		}()
	}
	wg.Wait()
}
