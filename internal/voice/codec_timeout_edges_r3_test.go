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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
)

type codecR3FakeClock struct {
	mu    sync.Mutex
	now   time.Time
	steps []time.Duration
}

func newCodecR3FakeClock(start time.Time) *codecR3FakeClock {
	return &codecR3FakeClock{now: start}
}

func (c *codecR3FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *codecR3FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.steps = append(c.steps, d)
}

func (c *codecR3FakeClock) Steps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Duration, len(c.steps))
	copy(out, c.steps)
	return out
}

func codecR3NewBridge(cfg Config, ctrlCap, audioCap int) (*upstreamBridge, *codecR3FakeClock, chan struct{}) {
	clk := newCodecR3FakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	cfg.Clock = clk.Now
	if cfg.Sleep == nil {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			if ctx != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			clk.Advance(d)
			return nil
		}
	}
	ctrlCh := make(chan outFrame, ctrlCap)
	audioCh := make(chan outFrame, audioCap)
	writerDone := make(chan struct{})
	return newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone), clk, writerDone
}

func codecR3WSURL(httpURL string) string {
	return "ws" + strings.TrimPrefix(httpURL, "http")
}

func TestCodecR3DecodeBoundedPCM16AndAlignBoundaries(t *testing.T) {
	t.Run("decode_bounded_pcm16_limits_and_errors", func(t *testing.T) {
		raw := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06}
		encoded := base64.StdEncoding.EncodeToString(raw)

		if got, err := decodeBoundedPCM16("", 8); err != nil || len(got) != 0 {
			t.Fatalf("empty decode = (%x, %v), want (empty, nil)", got, err)
		}
		if got, err := decodeBoundedPCM16(encoded, len(encoded)); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("exact bound decode = (%x, %v), want (%x, nil)", got, err, raw)
		}
		if _, err := decodeBoundedPCM16(encoded, len(encoded)-1); !errors.Is(err, errOversizedAudioFrame) {
			t.Fatalf("over bound err = %v, want errOversizedAudioFrame", err)
		}

		// Non-positive limit falls back to DefaultMaxAudioBase64Len.
		exactDefault := strings.Repeat("A", DefaultMaxAudioBase64Len)
		if got, err := decodeBoundedPCM16(exactDefault, 0); err != nil || len(got) != (DefaultMaxAudioBase64Len/4)*3 {
			t.Fatalf("default bound decode len=%d err=%v", len(got), err)
		}
		if _, err := decodeBoundedPCM16(exactDefault+"A", -5); !errors.Is(err, errOversizedAudioFrame) {
			t.Fatalf("default bound+1 err = %v, want errOversizedAudioFrame", err)
		}

		for _, bad := range []string{"@@@", "AA=", "A"} {
			if _, err := decodeBoundedPCM16(bad, 16); !errors.Is(err, errMalformedAudioFrame) {
				t.Fatalf("malformed %q err = %v, want errMalformedAudioFrame", bad, err)
			}
		}
	})

	t.Run("max_chunk_size_and_align_edges", func(t *testing.T) {
		cases := []struct {
			in   int
			want int
		}{
			{0, DefaultMaxPCMFrameBytes},
			{-10, DefaultMaxPCMFrameBytes},
			{1, 2},
			{2, 2},
			{3, 2},
			{DefaultMaxPCMFrameBytes + 1, DefaultMaxPCMFrameBytes},
		}
		for _, tc := range cases {
			if got := maxPCMChunkSize(tc.in); got != tc.want {
				t.Fatalf("maxPCMChunkSize(%d) = %d, want %d", tc.in, got, tc.want)
			}
		}

		if a, c := alignPCM16(nil, nil); a != nil || c != nil {
			t.Fatalf("align(nil,nil) = (%x, %x), want (nil, nil)", a, c)
		}
		if a, c := alignPCM16(nil, []byte{0xAA}); a != nil || !bytes.Equal(c, []byte{0xAA}) {
			t.Fatalf("align(nil, odd1) = (%x, %x)", a, c)
		}
		if a, c := alignPCM16([]byte{0xAA}, nil); a != nil || !bytes.Equal(c, []byte{0xAA}) {
			t.Fatalf("align(odd1, nil) = (%x, %x)", a, c)
		}
		if a, c := alignPCM16([]byte{0xAA}, []byte{0xBB}); !bytes.Equal(a, []byte{0xAA, 0xBB}) || c != nil {
			t.Fatalf("align(odd1, odd1) = (%x, %x)", a, c)
		}
		even := []byte{1, 2, 3, 4}
		if a, c := alignPCM16(nil, even); !bytes.Equal(a, even) || c != nil {
			t.Fatalf("align(nil, even) = (%x, %x)", a, c)
		}
	})

	t.Run("send_binary_for_epoch_bounds", func(t *testing.T) {
		b, _, writerDone := codecR3NewBridge(Config{}, 4, 4)
		defer func() {
			b.Close()
			close(writerDone)
		}()

		b.sendBinaryForEpoch(nil, 0)
		b.sendBinaryForEpoch([]byte{0x01, 0x02, 0x03}, 0)
		if m := b.Metrics(); m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 1 {
			t.Fatalf("odd send metrics = (%d, %d), want (1, 1)", m.MalformedAudioFrames, m.DroppedAudioFrames)
		}

		// Stale epoch drops immediately on the first chunk without enqueuing.
		payload := make([]byte, 2*DefaultMaxPCMFrameBytes)
		b.sendBinaryForEpoch(payload, 999)
		if m := b.Metrics(); m.StaleFramesDropped != 1 || len(b.audioCh) != 0 {
			t.Fatalf("stale send stale=%d queued=%d, want (1, 0)", m.StaleFramesDropped, len(b.audioCh))
		}

		// Current epoch splits cleanly into 2 exact-sized even chunks.
		b.sendBinaryForEpoch(payload, 0)
		if len(b.audioCh) != 2 {
			t.Fatalf("queued chunks = %d, want 2", len(b.audioCh))
		}
		for i := 0; i < 2; i++ {
			f := <-b.audioCh
			if f.msgType != websocket.MessageBinary || len(f.data) != DefaultMaxPCMFrameBytes {
				t.Fatalf("chunk %d type=%v len=%d", i, f.msgType, len(f.data))
			}
		}
	})
}

func TestCodecR3SanitizeControlTextAndResumeHandleBounds(t *testing.T) {
	if got := sanitizeControlText(" \t\r\n\x00 ", 10); got != "" {
		t.Fatalf("sanitizeControlText whitespace/ctrl = %q, want empty", got)
	}
	if got := sanitizeControlText("  héllo\x07\x7f wörld  ", 7); got != "héllo w" || utf8.RuneCountInString(got) != 7 {
		t.Fatalf("sanitizeControlText rune cap = %q (runes=%d)", got, utf8.RuneCountInString(got))
	}
	if got := sanitizeControlText("abc\x1fdef", 0); got != "abcdef" {
		t.Fatalf("sanitizeControlText unlimited = %q, want abcdef", got)
	}

	validCases := []struct {
		name   string
		handle string
		want   bool
	}{
		{"empty", "", false},
		{"exact_max", strings.Repeat("h", maxResumeHandleBytes), true},
		{"over_max", strings.Repeat("h", maxResumeHandleBytes+1), false},
		{"contains_space", "abc def", false},
		{"contains_del", "abc\x7fdef", false},
		{"contains_lf", "abc\ndef", false},
		{"boundary_ascii_bang_tilde", "!~", true},
	}
	for _, tc := range validCases {
		if got := isValidResumeHandle(tc.handle); got != tc.want {
			t.Fatalf("isValidResumeHandle(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	var nilAPIErr *geminiAPIError
	if nilAPIErr.Error() != "" {
		t.Fatalf("nil geminiAPIError.Error() = %q, want empty", nilAPIErr.Error())
	}
	if isNonRetryableGeminiError(nil) || isNonRetryableGeminiError(errors.New("transient")) {
		t.Fatalf("unexpected non-retryable classification")
	}
	wrapped := fmt.Errorf("wrap: %w", formatGeminiError(&geminiErrorPayload{Code: 400, Message: "bad request"}))
	if !isNonRetryableGeminiError(wrapped) {
		t.Fatalf("expected wrapped *geminiAPIError to be non-retryable")
	}

	longMsg := strings.Repeat("é", maxGeminiErrorMsgRunes+25)
	formatted := formatGeminiError(&geminiErrorPayload{Message: longMsg}).Error()
	const prefix = "gemini live error: "
	if !strings.HasPrefix(formatted, prefix) || utf8.RuneCountInString(strings.TrimPrefix(formatted, prefix)) != maxGeminiErrorMsgRunes {
		t.Fatalf("unexpected truncated formatted error len=%d", utf8.RuneCountInString(strings.TrimPrefix(formatted, prefix)))
	}
	if got := formatGeminiError(&geminiErrorPayload{Status: "UNAVAILABLE"}).Error(); got != "gemini live error: UNAVAILABLE" {
		t.Fatalf("status fallback = %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{Message: "\x00\x1f", Status: "\x7f"}).Error(); got != "gemini live error: unknown upstream error" {
		t.Fatalf("empty fallback = %q", got)
	}

	if got := sanitizeClientVoiceError(nil); got != "" {
		t.Fatalf("nil sanitizeClientVoiceError = %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error (429): quota exceeded")); got != "gemini live error (429): quota exceeded" {
		t.Fatalf("safe gemini error altered: %q", got)
	}
	for _, secretErr := range []error{
		errors.New("gemini live error: bad key value"),
		errors.New("gemini live error: http://internal.example.test"),
		errors.New("dial tcp 127.0.0.1:0: connection refused"),
	} {
		if got := sanitizeClientVoiceError(secretErr); got != "voice service temporarily unavailable" {
			t.Fatalf("sanitizeClientVoiceError(%q) = %q, want redacted", secretErr, got)
		}
	}
}

func TestCodecR3DialSetupTimeoutAndRetryCancelFakeClock(t *testing.T) {
	t.Run("max_attempts_clamped_and_fake_backoff_schedule", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		b, clk, writerDone := codecR3NewBridge(Config{
			APIKey:               "test-placeholder-token",
			Endpoint:             codecR3WSURL(srv.URL),
			MaxReconnectAttempts: 99,
			ReconnectBaseBackoff: 100 * time.Millisecond,
			ReconnectMaxBackoff:  500 * time.Millisecond,
		}, 64, 16)
		defer func() {
			b.Close()
			close(writerDone)
		}()

		conn, err := b.dialAndSetupWithRetry(context.Background(), "en", DefaultVoice, "", 0)
		if err == nil || conn != nil {
			t.Fatalf("expected failure, got conn=%v err=%v", conn, err)
		}
		if got := attempts.Load(); got != MaxAllowedReconnectAttempts+1 {
			t.Fatalf("attempts = %d, want %d", got, MaxAllowedReconnectAttempts+1)
		}
		wantSteps := []time.Duration{
			100 * time.Millisecond,
			200 * time.Millisecond,
			400 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
			500 * time.Millisecond,
		}
		gotSteps := clk.Steps()
		if len(gotSteps) != len(wantSteps) {
			t.Fatalf("sleep steps = %v, want %v", gotSteps, wantSteps)
		}
		for i := range wantSteps {
			if gotSteps[i] != wantSteps[i] {
				t.Fatalf("step %d = %v, want %v", i, gotSteps[i], wantSteps[i])
			}
		}
		if m := b.Metrics(); m.State != StateError || m.ReconnectAttempts != MaxAllowedReconnectAttempts || m.ReconnectFailures != 1 {
			t.Fatalf("unexpected metrics: %+v", m)
		}
	})

	t.Run("sleep_cancel_stops_retry_and_transitions_idle", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		var sleepCalls int
		b, _, writerDone := codecR3NewBridge(Config{
			APIKey:               "test-placeholder-token",
			Endpoint:             codecR3WSURL(srv.URL),
			MaxReconnectAttempts: 5,
			Sleep: func(_ context.Context, _ time.Duration) error {
				sleepCalls++
				if sleepCalls == 2 {
					cancel()
					return context.Canceled
				}
				return nil
			},
		}, 32, 8)
		defer func() {
			b.Close()
			close(writerDone)
		}()

		if _, err := b.dialAndSetupWithRetry(ctx, "en", DefaultVoice, "", 0); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if m := b.Metrics(); m.State != StateIdle || m.ReconnectAttempts != 2 || m.ReconnectFailures != 0 {
			t.Fatalf("unexpected metrics after sleep cancel: %+v", m)
		}
	})

	t.Run("setup_frame_limit_7_ok_vs_8_fail_and_non_retryable_on_retry", func(t *testing.T) {
		var mode atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
			switch mode.Load() {
			case 0:
				for i := 0; i < maxInvalidSetupFrames-1; i++ {
					_ = c.Write(r.Context(), websocket.MessageBinary, []byte{0x01})
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
			case 1:
				for i := 0; i < maxInvalidSetupFrames; i++ {
					_ = c.Write(r.Context(), websocket.MessageText, []byte("{bad"))
				}
			case 2:
				mode.Store(3)
				_ = c.Close(websocket.StatusInternalError, "transient")
				return
			case 3:
				raw, _ := json.Marshal(map[string]any{
					"error": map[string]any{"code": 403, "message": "forbidden"},
				})
				_ = c.Write(r.Context(), websocket.MessageText, raw)
			}
			_, _, _ = c.Read(r.Context())
		}))
		defer srv.Close()

		b, _, writerDone := codecR3NewBridge(Config{
			APIKey:               "test-placeholder-token",
			Endpoint:             codecR3WSURL(srv.URL),
			MaxReconnectAttempts: 4,
		}, 32, 8)
		defer func() {
			b.Close()
			close(writerDone)
		}()

		mode.Store(0)
		conn, err := b.dialAndSetupForEpoch(context.Background(), "en", DefaultVoice, "", 0)
		if err != nil {
			t.Fatalf("7 invalid setup frames should succeed, got err=%v", err)
		}
		_ = conn.CloseNow()
		if m := b.Metrics(); m.MalformedJSONFrames != maxInvalidSetupFrames-1 {
			t.Fatalf("malformed frames after 7 = %d, want %d", m.MalformedJSONFrames, maxInvalidSetupFrames-1)
		}

		mode.Store(1)
		if _, err := b.dialAndSetupForEpoch(context.Background(), "en", DefaultVoice, "", 0); err == nil {
			t.Fatalf("8 invalid setup frames should fail")
		}

		mode.Store(2)
		if _, err := b.dialAndSetupWithRetry(context.Background(), "en", DefaultVoice, "", 0); !isNonRetryableGeminiError(err) {
			t.Fatalf("expected non-retryable error on retry, got %v", err)
		}
		if m := b.Metrics(); m.ReconnectAttempts != 1 || m.ReconnectFailures != 1 {
			t.Fatalf("expected single retry before non-retryable break, got %+v", m)
		}
	})

	t.Run("backoff_base_ge_max_and_attempt_overflow_guard", func(t *testing.T) {
		b, _, writerDone := codecR3NewBridge(Config{
			ReconnectBaseBackoff: 5 * time.Second,
			ReconnectMaxBackoff:  2 * time.Second,
		}, 4, 4)
		defer func() {
			b.Close()
			close(writerDone)
		}()
		if got := b.reconnectBackoff(-3); got != 2*time.Second {
			t.Fatalf("base>=max negative attempt = %v, want 2s", got)
		}
		b.cfg.ReconnectBaseBackoff = 100 * time.Millisecond
		if got := b.reconnectBackoff(1000); got != 2*time.Second {
			t.Fatalf("overflow guard = %v, want 2s", got)
		}
	})
}

func TestCodecR3ReadUpstreamIdleTimeoutAndContextCancel(t *testing.T) {
	t.Run("idle_timeout_closes_upstream_and_emits_idle", func(t *testing.T) {
		closeErrCh := make(chan error, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, err = c.Read(r.Context())
			closeErrCh <- err
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, codecR3WSURL(srv.URL), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}

		b, _, writerDone := codecR3NewBridge(Config{
			IdleUpstreamTimeout: 25 * time.Millisecond,
		}, 16, 8)
		defer func() {
			b.Close()
			close(writerDone)
		}()

		b.mu.Lock()
		b.conn = conn
		b.turnActive = true
		b.transitionLocked(StateSpeaking)
		epoch := b.epoch
		b.wg.Add(1)
		b.mu.Unlock()

		b.readUpstreamLoop(conn, epoch)

		if m := b.Metrics(); m.State != StateIdle {
			t.Fatalf("state after idle timeout = %s, want idle", m.State)
		}
		select {
		case closeErr := <-closeErrCh:
			if closeErr == nil {
				t.Fatalf("expected upstream peer Read to observe close error on idle timeout")
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for server close observation")
		}

		foundIdle := false
		for len(b.ctrlCh) > 0 {
			f := <-b.ctrlCh
			if strings.Contains(string(f.data), `"state":"idle"`) {
				foundIdle = true
			}
		}
		if !foundIdle {
			t.Fatalf("expected STATUS idle frame on idle timeout")
		}
	})

	t.Run("bridge_close_cancels_read_loop_and_speak_precanceled", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
		}))
		defer srv.Close()

		dialCtx, dialCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer dialCancel()
		conn, _, err := websocket.Dial(dialCtx, codecR3WSURL(srv.URL), nil)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}

		b, _, writerDone := codecR3NewBridge(Config{
			IdleUpstreamTimeout: 30 * time.Second,
		}, 16, 8)

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := b.Speak(canceledCtx, "en", DefaultVoice, "hello", 0, 1); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled Speak err = %v, want context.Canceled", err)
		}
		if b.State() != StateIdle {
			t.Fatalf("state after pre-canceled Speak = %s, want idle", b.State())
		}

		b.mu.Lock()
		b.conn = conn
		b.turnActive = true
		b.transitionLocked(StateSpeaking)
		epoch := b.epoch
		b.wg.Add(1)
		b.mu.Unlock()

		go b.readUpstreamLoop(conn, epoch)
		b.Close()
		close(writerDone)

		if m := b.Metrics(); !m.Closed || m.State != StateClosed {
			t.Fatalf("expected closed bridge after Close(), got %+v", m)
		}
		for len(b.ctrlCh) > 0 {
			f := <-b.ctrlCh
			if strings.Contains(string(f.data), `"state":"idle"`) {
				t.Fatalf("unexpected STATUS idle frame emitted after Close()")
			}
		}
	})
}

func TestCodecR3ConcurrentTimeoutCancelAndDecodeRace(t *testing.T) {
	// Blocked control sender unblocks cleanly on epoch bump and on writerDone close.
	bSlow, _, writerDone := codecR3NewBridge(Config{}, 1, 4)
	if !bSlow.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte("fill")}, 0) {
		t.Fatalf("expected initial control frame enqueue to succeed")
	}
	bSlow.mu.Lock()
	bSlow.bumpEpochLocked()
	curEpoch := bSlow.epoch
	bSlow.mu.Unlock()

	resCh := make(chan bool, 1)
	go func() {
		resCh <- bSlow.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte("blocked")}, curEpoch)
	}()
	// Bump epoch directly while ctrlCh stays full so Stop()'s unscoped INTERRUPTED send cannot block.
	bSlow.mu.Lock()
	bSlow.bumpEpochLocked()
	bSlow.mu.Unlock()
	if <-resCh {
		t.Fatalf("expected superseded control frame send to return false")
	}

	<-bSlow.ctrlCh
	bSlow.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte("fill2")}, 0)
	resCh2 := make(chan bool, 1)
	go func() {
		resCh2 <- bSlow.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte("blocked2")}, 0)
	}()
	close(writerDone)
	if <-resCh2 {
		t.Fatalf("expected control frame send to return false on writerDone close")
	}
	bSlow.Close()

	// Concurrent helper + bridge operations under -race.
	b, _, wd := codecR3NewBridge(Config{
		ReconnectBaseBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:  80 * time.Millisecond,
	}, 8, 8)
	defer close(wd)

	drainDone := make(chan struct{})
	stopDrain := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-b.ctrlCh:
			case <-b.audioCh:
			case <-stopDrain:
				return
			}
		}
	}()

	sample := base64.StdEncoding.EncodeToString([]byte{0x01, 0x02, 0x03, 0x04})
	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int) {
			defer wg.Done()
			var carry []byte
			for i := 0; i < 100; i++ {
				if pcm, err := decodeBoundedPCM16(sample, 16); err == nil {
					_, carry = alignPCM16(carry, pcm[:(i%len(pcm))+1])
				}
				_ = sanitizeControlText("hello\x00world", 8)
				_ = isValidResumeHandle("handle-ok")
				_ = formatGeminiError(&geminiErrorPayload{Code: 500, Message: "err"})
				_ = b.reconnectBackoff(i)
				if i%10 == 0 {
					b.Stop()
				}
				if i%7 == 0 {
					b.sendBinaryForEpoch([]byte{0x01, 0x02}, 0)
				}
				_ = b.Metrics()
			}
		}(w)
	}
	wg.Wait()
	b.Close()
	close(stopDrain)
	<-drainDone
	if !b.Metrics().Closed {
		t.Fatalf("expected bridge closed")
	}
}

func BenchmarkCodecR3DecodeAndAlignPCM16(b *testing.B) {
	raw := bytes.Repeat([]byte{0x12, 0x34, 0x56}, 1024)
	encoded := base64.StdEncoding.EncodeToString(raw)
	var carry []byte
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		pcm, err := decodeBoundedPCM16(encoded, DefaultMaxAudioBase64Len)
		if err != nil {
			b.Fatal(err)
		}
		_, carry = alignPCM16(carry, pcm[:len(pcm)-1])
	}
}

func BenchmarkCodecR3FormatErrorAndResumeHandle(b *testing.B) {
	payload := &geminiErrorPayload{Code: 429, Message: "  rate limit\x00exceeded for session  "}
	handle := strings.Repeat("r", 128)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = formatGeminiError(payload)
		_ = isValidResumeHandle(handle)
	}
}
