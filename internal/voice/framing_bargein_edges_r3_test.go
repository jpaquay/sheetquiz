package voice

import (
	"bytes"
	"context"
	"encoding/base64"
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

type r3FakeClock struct {
	mu    sync.Mutex
	now   time.Time
	steps []time.Duration
}

func newR3FakeClock(start time.Time) *r3FakeClock {
	return &r3FakeClock{now: start}
}

func (c *r3FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *r3FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.steps = append(c.steps, d)
}

func r3DrainFrames(ch <-chan outFrame) []outFrame {
	var out []outFrame
	for {
		select {
		case f, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, f)
		default:
			return out
		}
	}
}

func r3WaitState(t *testing.T, ctx context.Context, b *upstreamBridge, want BridgeState) {
	t.Helper()
	for b.State() != want {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for bridge state %s (got %s)", want, b.State())
		default:
		}
	}
}

func r3WaitConnClosedOrMetric(t *testing.T, ctx context.Context, pred func() bool, desc string) {
	t.Helper()
	for !pred() {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s", desc)
		default:
		}
	}
}

// TestR3AlignPCM16CrossChunkSequenceAndCarryReset verifies arbitrary odd/even PCM16
// chunk splits preserve exact sample ordering and that malformed/error/interrupt
// boundaries in readUpstreamLoop reset lingering odd carry bytes.
func TestR3AlignPCM16CrossChunkSequenceAndCarryReset(t *testing.T) {
	full := []byte{0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B, 0x0C, 0x0D}
	splits := []int{1, 1, 3, 1, 0, 2, 5, 1}

	var (
		carry []byte
		got   []byte
		pos   int
	)
	for _, n := range splits {
		chunk := full[pos : pos+n]
		pos += n
		var aligned []byte
		aligned, carry = alignPCM16(carry, chunk)
		if len(aligned)%2 != 0 {
			t.Fatalf("aligned frame length must be even, got %d", len(aligned))
		}
		got = append(got, aligned...)
	}
	if len(carry) != 0 {
		t.Fatalf("expected empty carry after even total length, got %x", carry)
	}
	if !bytes.Equal(got, full) {
		t.Fatalf("reconstructed = %x, want %x", got, full)
	}

	// Verify carry resets on every disruptive frame type inside readUpstreamLoop.
	disruptive := []struct {
		name string
		send func(ctx context.Context, conn *websocket.Conn) error
	}{
		{
			name: "malformed_json",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageText, []byte("{bad-json"))
			},
		},
		{
			name: "binary_frame",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageBinary, []byte{0xFF, 0xFE})
			},
		},
		{
			name: "malformed_base64",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"%%%bad%%%"}}]}}}`))
			},
		},
		{
			name: "oversized_base64",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				big := strings.Repeat("A", DefaultMaxAudioBase64Len+4)
				raw, _ := json.Marshal(map[string]any{
					"serverContent": map[string]any{
						"modelTurn": map[string]any{
							"parts": []map[string]any{
								{"inlineData": map[string]string{"mimeType": "audio/pcm", "data": big}},
							},
						},
					},
				})
				return conn.Write(ctx, websocket.MessageText, raw)
			},
		},
		{
			name: "upstream_error",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":429,"message":"rate\nlimited\x00"}}`))
			},
		},
		{
			name: "interrupted",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"interrupted":true}}`))
			},
		},
		{
			name: "turn_complete",
			send: func(ctx context.Context, conn *websocket.Conn) error {
				return conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
			},
		},
	}

	oddB64 := base64.StdEncoding.EncodeToString([]byte{0xAA})
	cleanPair := []byte{0x11, 0x22}
	cleanB64 := base64.StdEncoding.EncodeToString(cleanPair)

	for _, tc := range disruptive {
		t.Run(tc.name, func(t *testing.T) {
			doneSend := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close(websocket.StatusNormalClosure, "")
				// Read setup frame and reply setupComplete.
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
				// Read Speak turn frame.
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
				// Seed 1-byte odd carry.
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"`+oddB64+`"}}]}}}`))
				_ = tc.send(r.Context(), conn)
				// Follow with clean even 2-byte PCM frame; if carry leaked this would be [0xAA, 0x11].
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"`+cleanB64+`"}}]}}}`))
				<-doneSend
			}))
			defer srv.Close()
			defer close(doneSend)

			ctrlCh := make(chan outFrame, 32)
			audioCh := make(chan outFrame, 32)
			writerDone := make(chan struct{})
			defer close(writerDone)

			b := newUpstreamBridge(Config{
				APIKey:   "test-key",
				Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
				Clock:    newR3FakeClock(time.Unix(1700000000, 0)).Now,
			}, ctrlCh, audioCh, writerDone)
			defer b.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := b.Speak(ctx, "en", DefaultVoice, "carry test", 0, 1); err != nil {
				t.Fatalf("Speak: %v", err)
			}

			var bin outFrame
			select {
			case bin = <-audioCh:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for aligned audio frame in %s", tc.name)
			}
			if bin.msgType != websocket.MessageBinary || !bytes.Equal(bin.data, cleanPair) {
				t.Fatalf("carry leaked after %s: got=%x want=%x", tc.name, bin.data, cleanPair)
			}
		})
	}
}

// TestR3SendBinaryForEpochMultiChunkEvictionAndFence verifies bounded oldest-eviction
// across multi-chunk PCM payloads, epoch fencing, closed-bridge no-ops, and odd-frame
// validation ordering.
func TestR3SendBinaryForEpochMultiChunkEvictionAndFence(t *testing.T) {
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 2)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	b.mu.Lock()
	b.epoch = 5
	b.mu.Unlock()

	// 4 chunks: [65536, 65536, 65536, 4]. audioCh cap=2 -> chunks 0,1 evicted; 2,3 kept.
	payload := make([]byte, 3*DefaultMaxPCMFrameBytes+4)
	for i := range 4 {
		off := i * DefaultMaxPCMFrameBytes
		payload[off] = byte(i + 1)
		payload[off+1] = 0xEE
	}
	b.sendBinaryForEpoch(payload, 5)

	frames := r3DrainFrames(audioCh)
	if len(frames) != 2 {
		t.Fatalf("len(audioCh) = %d, want 2", len(frames))
	}
	if frames[0].data[0] != 3 || len(frames[0].data) != DefaultMaxPCMFrameBytes {
		t.Fatalf("chunk0 marker=%d len=%d, want 3/%d", frames[0].data[0], len(frames[0].data), DefaultMaxPCMFrameBytes)
	}
	if frames[1].data[0] != 4 || len(frames[1].data) != 4 {
		t.Fatalf("chunk1 marker=%d len=%d, want 4/4", frames[1].data[0], len(frames[1].data))
	}
	m := b.Metrics()
	if m.EvictedAudioFrames != 2 || m.DroppedAudioFrames != 2 {
		t.Fatalf("expected evicted=2 dropped=2, got %+v", m)
	}

	// Stale epoch even payload is dropped without touching audioCh or eviction counters.
	b.sendBinaryForEpoch([]byte{0x01, 0x02}, 4)
	if len(audioCh) != 0 {
		t.Fatalf("stale epoch frame must not enqueue, got len=%d", len(audioCh))
	}
	m = b.Metrics()
	if m.StaleFramesDropped != 1 || m.EvictedAudioFrames != 2 || m.DroppedAudioFrames != 2 {
		t.Fatalf("unexpected metrics after stale even frame: %+v", m)
	}

	// Odd-length payload fails framing validation before epoch check.
	b.sendBinaryForEpoch([]byte{0x01, 0x02, 0x03}, 4)
	m = b.Metrics()
	if m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 3 {
		t.Fatalf("expected malformed=1 dropped=3 after odd frame, got %+v", m)
	}

	// Closed bridge ignores even frames silently.
	b.Close()
	before := b.Metrics()
	b.sendBinaryForEpoch([]byte{0x01, 0x02}, 5)
	after := b.Metrics()
	if after.DroppedAudioFrames != before.DroppedAudioFrames || after.StaleFramesDropped != before.StaleFramesDropped {
		t.Fatalf("closed bridge must not increment counters: before=%+v after=%+v", before, after)
	}
}

// TestR3ReadUpstreamLoopResumeHandleValidationAndGoAway tests resume handle
// boundary/character validation, goAway transitions, bundled interrupt+turnComplete
// suppression and ordering, and superseded-epoch fencing inside readUpstreamLoop.
func TestR3ReadUpstreamLoopResumeHandleValidationAndGoAway(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fakeClk := newR3FakeClock(time.Unix(1700000000, 0))
	sendCh := make(chan string, 16)
	doneSrv := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		for {
			select {
			case msg, ok := <-sendCh:
				if !ok {
					return
				}
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(msg))
			case <-doneSrv:
				return
			}
		}
	}))
	defer srv.Close()
	defer close(doneSrv)

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:   "test-key",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
		Clock:    fakeClk.Now,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(ctx, "en", DefaultVoice, "resume & goAway", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	_ = r3DrainFrames(ctrlCh)

	// Valid handle stored; invalid handles must never overwrite it.
	sendCh <- `{"sessionResumptionUpdate":{"newHandle":"good-handle-1"}}`
	r3WaitConnClosedOrMetric(t, ctx, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.resumeHandle == "good-handle-1"
	}, "good-handle-1 stored")

	for _, bad := range []string{"", "has space", "ctrl\nchar", "del\x7f", strings.Repeat("x", maxResumeHandleBytes+1)} {
		raw, _ := json.Marshal(map[string]any{
			"sessionResumptionUpdate": map[string]string{"newHandle": bad},
		})
		sendCh <- string(raw)
	}
	// Exact boundary handle (maxResumeHandleBytes) must succeed.
	maxHandle := strings.Repeat("H", maxResumeHandleBytes)
	maxRaw, _ := json.Marshal(map[string]any{
		"sessionResumptionUpdate": map[string]string{"newHandle": maxHandle},
	})
	sendCh <- string(maxRaw)
	r3WaitConnClosedOrMetric(t, ctx, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.resumeHandle == maxHandle
	}, "max-length handle stored")

	// Pre-populate audioCh with stale buffered audio, then send bundled interrupted + turnComplete
	// + modelTurn audio + outputTranscription.
	audioCh <- outFrame{msgType: websocket.MessageBinary, data: []byte{0x01, 0x02}}
	audioCh <- outFrame{msgType: websocket.MessageBinary, data: []byte{0x03, 0x04}}
	validB64 := base64.StdEncoding.EncodeToString([]byte{0x99, 0x88})
	sendCh <- `{"serverContent":{"interrupted":true,"turnComplete":true,"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"` + validB64 + `"}}]},"outputTranscription":{"text":"must-not-emit"}}}`

	var ctrlTypes []string
	for len(ctrlTypes) < 2 {
		select {
		case f := <-ctrlCh:
			var probe struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(f.data, &probe); err == nil {
				ctrlTypes = append(ctrlTypes, probe.Type)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for INTERRUPTED+TURN_COMPLETE, got %v", ctrlTypes)
		}
	}
	if len(ctrlTypes) != 2 || ctrlTypes[0] != "INTERRUPTED" || ctrlTypes[1] != "TURN_COMPLETE" {
		t.Fatalf("ctrlTypes = %v, want [INTERRUPTED TURN_COMPLETE]", ctrlTypes)
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected audioCh drained and suppressed audio dropped, got len=%d", len(audioCh))
	}
	if b.State() != StateIdle || b.Metrics().DrainedAudioFrames != 2 {
		t.Fatalf("expected StateIdle and drained=2, got state=%s metrics=%+v", b.State(), b.Metrics())
	}

	// Send goAway and verify transition + STATUS detail.
	sendCh <- `{"goAway":{"timeLeft":"12s"}}`
	r3WaitState(t, ctx, b, StateReconnecting)
	var gotDetail string
	select {
	case f := <-ctrlCh:
		var ev map[string]string
		_ = json.Unmarshal(f.data, &ev)
		if ev["type"] != "STATUS" || ev["state"] != "reconnecting" {
			t.Fatalf("unexpected goAway frame: %+v", ev)
		}
		gotDetail = ev["detail"]
	case <-ctx.Done():
		t.Fatal("timed out waiting for goAway STATUS frame")
	}
	if gotDetail != "12s" {
		t.Fatalf("goAway detail = %q, want 12s", gotDetail)
	}

	// Bump epoch to simulate supersession; subsequent goAway/handle update must be dropped.
	b.mu.Lock()
	b.bumpEpochLocked()
	b.mu.Unlock()
	sendCh <- `{"sessionResumptionUpdate":{"newHandle":"stale-handle"},"goAway":{"timeLeft":"1s"}}`
	r3WaitConnClosedOrMetric(t, ctx, func() bool {
		return b.Metrics().StaleFramesDropped > 0
	}, "stale frame drop after epoch bump")
	b.mu.Lock()
	saved := b.resumeHandle
	b.mu.Unlock()
	if saved != maxHandle {
		t.Fatalf("superseded epoch overwrote resumeHandle: got len=%d want len=%d", len(saved), len(maxHandle))
	}
	close(sendCh)
}

// TestR3ReadUpstreamLoopErrorSanitizationAndClientErrorGuard verifies control-char
// stripping and length clamping of Gemini error messages and client error redaction.
func TestR3ReadUpstreamLoopErrorSanitizationAndClientErrorGuard(t *testing.T) {
	if got := sanitizeClientVoiceError(errors.New("gemini live error (400): bad prompt")); !strings.Contains(got, "gemini live error (400)") {
		t.Fatalf("safe gemini error should pass through, got %q", got)
	}
	for _, secret := range []string{
		"gemini live error: invalid api key=SECRET",
		"gemini live error: dial http://internal",
		"random internal failure",
	} {
		if got := sanitizeClientVoiceError(errors.New(secret)); got != "voice service temporarily unavailable" {
			t.Fatalf("expected sanitized error for %q, got %q", secret, got)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dirty := "bad\r\n\x00\x7f" + strings.Repeat("Z", maxGeminiErrorMsgRunes+50)
	errPayload, _ := json.Marshal(map[string]any{
		"error": map[string]any{"code": 500, "message": dirty},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		_ = conn.Write(r.Context(), websocket.MessageText, errPayload)
		<-ctx.Done()
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:   "test-key",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(ctx, "en", DefaultVoice, "err sanitize", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	r3WaitState(t, ctx, b, StateError)
	lastErr := b.Metrics().LastError
	if strings.ContainsAny(lastErr, "\r\n\x00\x7f") {
		t.Fatalf("LastError retained control chars: %q", lastErr)
	}
	prefix := "gemini live error (500): "
	if !strings.HasPrefix(lastErr, prefix) {
		t.Fatalf("LastError missing prefix: %q", lastErr)
	}
	msgPart := strings.TrimPrefix(lastErr, prefix)
	if len(msgPart) > maxGeminiErrorMsgRunes {
		t.Fatalf("sanitized error message len=%d exceeds %d", len(msgPart), maxGeminiErrorMsgRunes)
	}
}

// TestR3DialAndSetupRetryFakeClockCapAndResumeHandlePayload verifies exact
// exponential backoff capping with a fake clock/sleep, sessionResumption.handle
// forwarding, and clean cancel rollback to StateIdle.
func TestR3DialAndSetupRetryFakeClockCapAndResumeHandlePayload(t *testing.T) {
	t.Run("exponential_cap_and_resume_handle_forwarded", func(t *testing.T) {
		var (
			dials      atomic.Int32
			seenHandle atomic.Value
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := dials.Add(1)
			if n <= 3 {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			_, raw, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var setup struct {
				Setup struct {
					SessionResumption struct {
						Handle string `json:"handle"`
					} `json:"sessionResumption"`
				} `json:"setup"`
			}
			_ = json.Unmarshal(raw, &setup)
			seenHandle.Store(setup.Setup.SessionResumption.Handle)
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
			_, _, _ = conn.Read(r.Context()) // turn payload
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		}))
		defer srv.Close()

		fakeClk := newR3FakeClock(time.Unix(1700000000, 0))
		ctrlCh := make(chan outFrame, 32)
		audioCh := make(chan outFrame, 8)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{
			APIKey:               "test-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 4,
			ReconnectBaseBackoff: 100 * time.Millisecond,
			ReconnectMaxBackoff:  250 * time.Millisecond,
			Clock:                fakeClk.Now,
			Sleep: func(_ context.Context, d time.Duration) error {
				fakeClk.Advance(d)
				return nil
			},
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		b.mu.Lock()
		b.resumeHandle = "valid-handle-1"
		b.activeLang = "en"
		b.activeVoice = DefaultVoice
		b.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := b.Speak(ctx, "en", DefaultVoice, "resume retry", 0, 7); err != nil {
			t.Fatalf("Speak: %v", err)
		}
		if dials.Load() != 4 {
			t.Fatalf("dials = %d, want 4", dials.Load())
		}
		wantSteps := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}
		if len(fakeClk.steps) != len(wantSteps) {
			t.Fatalf("sleep steps = %v, want %v", fakeClk.steps, wantSteps)
		}
		for i := range wantSteps {
			if fakeClk.steps[i] != wantSteps[i] {
				t.Fatalf("sleep[%d] = %v, want %v", i, fakeClk.steps[i], wantSteps[i])
			}
		}
		if got, _ := seenHandle.Load().(string); got != "valid-handle-1" {
			t.Fatalf("forwarded resume handle = %q, want valid-handle-1", got)
		}
		m := b.Metrics()
		if m.ReconnectAttempts != 3 || m.ReconnectSuccesses != 1 || m.ReconnectFailures != 0 {
			t.Fatalf("unexpected metrics: %+v", m)
		}
	})

	t.Run("cancel_during_fake_sleep_rolls_back_to_idle", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "down", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		ctx, cancel := context.WithCancel(context.Background())
		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "test-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 3,
			ReconnectBaseBackoff: 50 * time.Millisecond,
			Sleep: func(c context.Context, _ time.Duration) error {
				cancel()
				return c.Err()
			},
		}, make(chan outFrame, 16), make(chan outFrame, 8), writerDone)
		defer b.Close()

		err := b.Speak(ctx, "en", DefaultVoice, "cancel sleep", 0, 1)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if b.State() != StateIdle {
			t.Fatalf("expected StateIdle after cancel in retry sleep, got %s", b.State())
		}
	})
}

// TestR3SpeakTurnRotationAndPersonaChangeClearResumeHandle verifies that reaching
// maxTurnsPerUpstreamConn or changing voice/lang forces a fresh upstream connection
// and clears resumeHandle so stale conditioning never carries across sessions.
func TestR3SpeakTurnRotationAndPersonaChangeClearResumeHandle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var (
		mu      sync.Mutex
		handles []string
		conns   atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		conns.Add(1)
		_, setupRaw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var setup struct {
			Setup struct {
				SessionResumption struct {
					Handle string `json:"handle"`
				} `json:"sessionResumption"`
			} `json:"setup"`
		}
		_ = json.Unmarshal(setupRaw, &setup)
		mu.Lock()
		handles = append(handles, setup.Setup.SessionResumption.Handle)
		mu.Unlock()
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		}
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{
		APIKey:   "test-key",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	waitTurnDone := func() {
		t.Helper()
		for {
			select {
			case f := <-ctrlCh:
				var probe struct {
					Type string `json:"type"`
				}
				if err := json.Unmarshal(f.data, &probe); err == nil && probe.Type == "TURN_COMPLETE" {
					return
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for TURN_COMPLETE")
			}
		}
	}

	// Execute maxTurnsPerUpstreamConn turns on the first connection.
	for i := range maxTurnsPerUpstreamConn {
		if err := b.Speak(ctx, "en", "Puck", "turn", i, int64(i+1)); err != nil {
			t.Fatalf("Speak turn %d: %v", i, err)
		}
		waitTurnDone()
	}
	if conns.Load() != 1 {
		t.Fatalf("expected 1 reused connection for %d turns, got %d", maxTurnsPerUpstreamConn, conns.Load())
	}

	// Seed a handle; turn maxTurnsPerUpstreamConn+1 must rotate AND clear the handle.
	b.mu.Lock()
	b.resumeHandle = "must-be-cleared-on-rotate"
	b.mu.Unlock()
	if err := b.Speak(ctx, "en", "Puck", "turn-rotate", 0, 99); err != nil {
		t.Fatalf("Speak rotate: %v", err)
	}
	waitTurnDone()
	if conns.Load() != 2 {
		t.Fatalf("expected new connection after rotation, got %d", conns.Load())
	}

	// Changing voice must force a third connection AND clear resumeHandle.
	b.mu.Lock()
	b.resumeHandle = "must-be-cleared-on-voice-change"
	b.mu.Unlock()
	if err := b.Speak(ctx, "en", "Aoede", "turn-voice", 0, 100); err != nil {
		t.Fatalf("Speak voice change: %v", err)
	}
	waitTurnDone()

	// Changing lang must force a fourth connection AND clear resumeHandle.
	b.mu.Lock()
	b.resumeHandle = "must-be-cleared-on-lang-change"
	b.mu.Unlock()
	if err := b.Speak(ctx, "fr", "Aoede", "turn-lang", 0, 101); err != nil {
		t.Fatalf("Speak lang change: %v", err)
	}
	waitTurnDone()

	if conns.Load() != 4 {
		t.Fatalf("expected 4 total connections, got %d", conns.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	for i, h := range handles {
		if h != "" {
			t.Fatalf("conn %d unexpectedly forwarded stale resume handle %q", i, h)
		}
	}
}

// TestR3ConcurrentBargeInAudioBurstControlPriorityEpochFenceRace hammers concurrent
// binary/JSON/control epoch-scoped sends, Stop(), Metrics(), Transitions(), and fake
// backward/forward clock steps under -race with zero sleeps.
func TestR3ConcurrentBargeInAudioBurstControlPriorityEpochFenceRace(t *testing.T) {
	fakeClk := newR3FakeClock(time.Unix(1700000000, 0))
	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})

	b := newUpstreamBridge(Config{
		Clock: fakeClk.Now,
	}, ctrlCh, audioCh, writerDone)

	stopDrain := make(chan struct{})
	var drainWG sync.WaitGroup
	drainWG.Add(1)
	go func() {
		defer drainWG.Done()
		for {
			select {
			case <-ctrlCh:
				continue
			default:
			}
			select {
			case <-ctrlCh:
			case <-audioCh:
			case <-stopDrain:
				return
			}
		}
	}()

	var wg sync.WaitGroup
	// Audio & JSON burst writers using both current and stale epochs.
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pcm := []byte{0x01, 0x02, 0x03, 0x04}
			for i := range 60 {
				b.mu.Lock()
				ep := b.epoch
				b.mu.Unlock()
				if i%3 == 0 && ep > 0 {
					ep--
				}
				b.sendBinaryForEpoch(pcm, ep)
				b.sendJSONForEpoch(map[string]int{"seq": i}, ep)
				b.sendControlJSONForEpoch(map[string]string{"type": "STATUS"}, ep)
			}
		}()
	}

	// Concurrent Stop() + backward/forward fake clock skew (flush duration clamps to >= 0).
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			if i%2 == 0 {
				fakeClk.Advance(-5 * time.Millisecond)
			} else {
				fakeClk.Advance(10 * time.Millisecond)
			}
			b.Stop()
		}
	}()

	// Concurrent readers inspecting Metrics(), Transitions(), and State().
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 80 {
			_ = b.State()
			m := b.Metrics()
			if m.InvalidTransitions != 0 {
				t.Errorf("unexpected invalid transition count: %d", m.InvalidTransitions)
			}
			if m.LastInterruptFlush < 0 {
				t.Errorf("negative LastInterruptFlush: %v", m.LastInterruptFlush)
			}
			_ = b.Transitions()
		}
	}()

	wg.Wait()
	b.Close()
	close(stopDrain)
	close(writerDone)
	drainWG.Wait()

	final := b.Metrics()
	if final.State != StateClosed || !final.Closed {
		t.Fatalf("expected closed terminal state, got %+v", final)
	}
	if final.InvalidTransitions != 0 {
		t.Fatalf("expected zero invalid transitions, got %d", final.InvalidTransitions)
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected drained audioCh after Close, got len=%d", len(audioCh))
	}
	// Stop after Close must be a safe no-op.
	b.Stop()
	if b.State() != StateClosed {
		t.Fatalf("state changed after Close+Stop: %s", b.State())
	}
}
