package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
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

func TestDecodeBoundedPCM16AndMaxChunkSize(t *testing.T) {
	raw := []byte{0x10, 0x20, 0x30, 0x40}
	encoded := base64.StdEncoding.EncodeToString(raw)

	got, err := decodeBoundedPCM16(encoded, len(encoded))
	if err != nil {
		t.Fatalf("expected exact-boundary payload to decode, got err=%v", err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("decoded = %x, want %x", got, raw)
	}

	if _, err := decodeBoundedPCM16(encoded, len(encoded)-1); !errors.Is(err, errOversizedAudioFrame) {
		t.Fatalf("expected errOversizedAudioFrame, got %v", err)
	}

	if _, err := decodeBoundedPCM16("!!!not-base64!!!", 64); !errors.Is(err, errMalformedAudioFrame) {
		t.Fatalf("expected errMalformedAudioFrame, got %v", err)
	}

	if got, err := decodeBoundedPCM16(encoded, 0); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("default maxBase64Len failed: got=%x err=%v", got, err)
	}

	chunkCases := []struct {
		in   int
		want int
	}{
		{-10, DefaultMaxPCMFrameBytes},
		{0, DefaultMaxPCMFrameBytes},
		{1, 2},
		{2, 2},
		{3, 2},
		{7, 6},
		{1024, 1024},
	}
	for _, tc := range chunkCases {
		if got := maxPCMChunkSize(tc.in); got != tc.want {
			t.Fatalf("maxPCMChunkSize(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestAlignPCM16EdgeCases(t *testing.T) {
	if aligned, carry := alignPCM16(nil, nil); aligned != nil || carry != nil {
		t.Fatalf("nil+nil = (%v, %v), want (nil, nil)", aligned, carry)
	}
	if aligned, carry := alignPCM16([]byte{0xAA}, nil); len(aligned) != 0 || !bytes.Equal(carry, []byte{0xAA}) {
		t.Fatalf("carry+nil = (%v, %v), want (empty, [0xAA])", aligned, carry)
	}
	// Defensive: even if caller passed >1 carry byte, alignment stays even and carry <= 1.
	aligned, carry := alignPCM16([]byte{0x01, 0x02, 0x03}, []byte{0x04, 0x05})
	if !bytes.Equal(aligned, []byte{0x01, 0x02, 0x03, 0x04}) || !bytes.Equal(carry, []byte{0x05}) {
		t.Fatalf("multi-carry = (%x, %x), want (01020304, 05)", aligned, carry)
	}
}

func TestSendBinaryForEpochBoundsAndAlignment(t *testing.T) {
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Empty frame is a no-op.
	b.sendBinaryForEpoch(nil, 0)
	b.sendBinaryForEpoch([]byte{}, 0)
	if len(audioCh) != 0 || b.Metrics().DroppedAudioFrames != 0 {
		t.Fatalf("empty binary frame should be ignored: len=%d metrics=%+v", len(audioCh), b.Metrics())
	}

	// Odd-length PCM16 frame is rejected at the bridge boundary.
	b.sendBinaryForEpoch([]byte{0x01, 0x02, 0x03}, 0)
	if len(audioCh) != 0 {
		t.Fatalf("odd-length PCM16 frame must not be queued, got len=%d", len(audioCh))
	}
	m := b.Metrics()
	if m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 1 {
		t.Fatalf("expected malformed=1 dropped=1, got %+v", m)
	}

	// Oversized even PCM payload is split into bounded even-length chunks preserving exact order.
	totalLen := 2*DefaultMaxPCMFrameBytes + 6
	payload := make([]byte, totalLen)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	b.sendBinaryForEpoch(payload, 0)

	var (
		got        []byte
		chunkSizes []int
	)
	for len(audioCh) > 0 {
		f := <-audioCh
		if f.msgType != websocket.MessageBinary {
			t.Fatalf("expected binary frame, got %v", f.msgType)
		}
		if len(f.data)%2 != 0 || len(f.data) > DefaultMaxPCMFrameBytes {
			t.Fatalf("chunk violates PCM16 framing bounds: len=%d", len(f.data))
		}
		chunkSizes = append(chunkSizes, len(f.data))
		got = append(got, f.data...)
	}
	wantSizes := []int{DefaultMaxPCMFrameBytes, DefaultMaxPCMFrameBytes, 6}
	if len(chunkSizes) != len(wantSizes) {
		t.Fatalf("chunkSizes = %v, want %v", chunkSizes, wantSizes)
	}
	for i := range wantSizes {
		if chunkSizes[i] != wantSizes[i] {
			t.Fatalf("chunkSizes = %v, want %v", chunkSizes, wantSizes)
		}
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("reassembled PCM payload does not match input")
	}
}

func TestReadUpstreamLoopDropsOversizedMalformedAndBundledInterruptAudio(t *testing.T) {
	// Prepare one oversized base64 payload just over DefaultMaxAudioBase64Len.
	oversized := strings.Repeat("A", DefaultMaxAudioBase64Len+4)
	oddFirst := base64.StdEncoding.EncodeToString([]byte{0x11, 0x22, 0x33})
	freshAfterReset := base64.StdEncoding.EncodeToString([]byte{0x44, 0x55})
	staleBundled := base64.StdEncoding.EncodeToString([]byte{0xDE, 0xAD})

	releaseInterrupt := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		c.SetReadLimit(DefaultUpstreamWSReadLimit)
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		msgs := []string{
			// 1. Odd chunk emits [0x11, 0x22] and carries 0x33.
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + oddFirst + `"}}]}}}`,
			// 2. Malformed base64 must increment MalformedAudioFrames and clear carry 0x33.
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"%%%bad%%%"}}]}}}`,
			// 3. Valid chunk immediately after malformed must NOT be shifted by 0x33.
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + freshAfterReset + `"}}]}}}`,
			// 4. Another odd chunk + oversized chunk (must increment OversizedAudioFrames and clear carry).
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + oddFirst + `"}}]}}}`,
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + oversized + `"}}]}}}`,
		}
		for _, m := range msgs {
			if err := c.Write(r.Context(), websocket.MessageText, []byte(m)); err != nil {
				return
			}
		}
		<-releaseInterrupt
		// 5. Interrupted bundled with stale audio/transcript + turnComplete must drop stale media.
		bundled := `{"serverContent":{"interrupted":true,"turnComplete":true,"modelTurn":{"parts":[{"inlineData":{"data":"` + staleBundled + `"}}]},"outputTranscription":{"text":"stale"}}}`
		_ = c.Write(r.Context(), websocket.MessageText, []byte(bundled))
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:              "test-key",
		Model:               DefaultModel,
		Voice:               DefaultVoice,
		Endpoint:            "ws" + strings.TrimPrefix(srv.URL, "http"),
		IdleUpstreamTimeout: 5 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(context.Background(), "en", DefaultVoice, "bounds check", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}

	// Collect all 3 valid PCM frames ([0x11,0x22], [0x44,0x55], [0x11,0x22]) before interrupt drains audioCh.
	var gotPCM []byte
	wantPCM := []byte{0x11, 0x22, 0x44, 0x55, 0x11, 0x22}
	deadline := time.After(3 * time.Second)
	for len(gotPCM) < len(wantPCM) {
		select {
		case f := <-audioCh:
			if f.msgType != websocket.MessageBinary {
				t.Fatalf("unexpected non-binary audio frame: %s", string(f.data))
			}
			if len(f.data)%2 != 0 {
				t.Fatalf("emitted odd-length PCM frame: %x", f.data)
			}
			gotPCM = append(gotPCM, f.data...)
		case <-deadline:
			close(releaseInterrupt)
			t.Fatalf("timed out waiting for PCM frames, got=%x want=%x", gotPCM, wantPCM)
		}
	}
	if !bytes.Equal(gotPCM, wantPCM) {
		close(releaseInterrupt)
		t.Fatalf("got PCM = %x, want %x", gotPCM, wantPCM)
	}

	close(releaseInterrupt)
	b.wg.Wait()

	// No stale media from the bundled interrupted message may enter audioCh.
	if len(audioCh) != 0 {
		f := <-audioCh
		t.Fatalf("leaked stale frame after bundled interrupt: type=%v data=%x", f.msgType, f.data)
	}

	var ctrlTypes []string
	for len(ctrlCh) > 0 {
		var ev map[string]any
		raw := (<-ctrlCh).data
		if err := json.Unmarshal(raw, &ev); err == nil {
			if typ, ok := ev["type"].(string); ok {
				ctrlTypes = append(ctrlTypes, typ)
			}
		}
	}
	joined := strings.Join(ctrlTypes, ",")
	if !strings.Contains(joined, "INTERRUPTED") || !strings.Contains(joined, "TURN_COMPLETE") {
		t.Fatalf("expected INTERRUPTED and TURN_COMPLETE in control events, got %v", ctrlTypes)
	}

	m := b.Metrics()
	if m.MalformedAudioFrames != 1 {
		t.Fatalf("MalformedAudioFrames = %d, want 1", m.MalformedAudioFrames)
	}
	if m.OversizedAudioFrames != 1 {
		t.Fatalf("OversizedAudioFrames = %d, want 1", m.OversizedAudioFrames)
	}
	if m.DroppedAudioFrames < 2 {
		t.Fatalf("DroppedAudioFrames = %d, want >= 2", m.DroppedAudioFrames)
	}
}

func TestBackpressureNilUnbufferedAndConcurrentSaturation(t *testing.T) {
	writerDone := make(chan struct{})
	defer close(writerDone)

	// Nil audioCh fails fast without blocking.
	bNil := newUpstreamBridge(Config{}, make(chan outFrame, 4), nil, writerDone)
	if bNil.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2}}, 0) {
		t.Fatal("sendAudioFrameForEpoch with nil audioCh must return false")
	}
	if bNil.Metrics().DroppedAudioFrames != 1 {
		t.Fatalf("expected DroppedAudioFrames=1 on nil audioCh, got %+v", bNil.Metrics())
	}
	bNil.Close()

	// Unbuffered audioCh with no reader fails fast without blocking.
	bUnbuf := newUpstreamBridge(Config{}, make(chan outFrame, 4), make(chan outFrame), writerDone)
	if bUnbuf.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2}}, 0) {
		t.Fatal("sendAudioFrameForEpoch with unbuffered audioCh and no reader must return false")
	}
	if bUnbuf.Metrics().DroppedAudioFrames != 1 {
		t.Fatalf("expected DroppedAudioFrames=1 on unbuffered audioCh, got %+v", bUnbuf.Metrics())
	}
	bUnbuf.Close()

	// Concurrent producers + Stop() drains against a tiny bounded queue under -race.
	const queueCap = 4
	ctrlCh := make(chan outFrame, 256)
	audioCh := make(chan outFrame, queueCap)
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	var wg sync.WaitGroup
	const producers = 8
	const framesPerProducer = 50
	for p := range producers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range framesPerProducer {
				if i%17 == 0 && id%2 == 0 {
					b.Stop()
					continue
				}
				b.sendBinary([]byte{byte(id), byte(i)})
			}
		}(p)
	}
	wg.Wait()

	if len(audioCh) > queueCap {
		t.Fatalf("audioCh exceeded bound: len=%d cap=%d", len(audioCh), queueCap)
	}
	m := b.Metrics()
	if m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions, got %d", m.InvalidTransitions)
	}
	if m.DroppedAudioFrames < m.EvictedAudioFrames {
		t.Fatalf("dropped (%d) should be >= evicted (%d)", m.DroppedAudioFrames, m.EvictedAudioFrames)
	}
	if m.EvictedAudioFrames+m.DrainedAudioFrames == 0 {
		t.Fatalf("expected backpressure eviction or drain activity, got %+v", m)
	}
}

func TestReconnectBackoffExactScheduleAndOverflowGuards(t *testing.T) {
	cases := []struct {
		name    string
		base    time.Duration
		max     time.Duration
		attempt int
		want    time.Duration
	}{
		{name: "defaults_negative_attempt", base: 0, max: 0, attempt: -3, want: DefaultReconnectBaseBackoff},
		{name: "defaults_attempt_0", base: 0, max: 0, attempt: 0, want: 150 * time.Millisecond},
		{name: "defaults_attempt_1", base: 0, max: 0, attempt: 1, want: 300 * time.Millisecond},
		{name: "defaults_attempt_2", base: 0, max: 0, attempt: 2, want: 600 * time.Millisecond},
		{name: "defaults_attempt_3", base: 0, max: 0, attempt: 3, want: 1200 * time.Millisecond},
		{name: "defaults_attempt_4_capped", base: 0, max: 0, attempt: 4, want: 2 * time.Second},
		{name: "odd_max_exact_double_before_cap", base: 50 * time.Millisecond, max: 101 * time.Millisecond, attempt: 1, want: 100 * time.Millisecond},
		{name: "odd_max_caps_after_double", base: 50 * time.Millisecond, max: 101 * time.Millisecond, attempt: 2, want: 101 * time.Millisecond},
		{name: "base_gt_max_clamps", base: 500 * time.Millisecond, max: 200 * time.Millisecond, attempt: 0, want: 200 * time.Millisecond},
		{name: "base_eq_max_constant", base: 100 * time.Millisecond, max: 100 * time.Millisecond, attempt: 5, want: 100 * time.Millisecond},
		{name: "negative_base_max_use_defaults", base: -5 * time.Second, max: -1 * time.Second, attempt: 1, want: 300 * time.Millisecond},
		{name: "huge_attempt_no_overflow", base: 1, max: time.Duration(math.MaxInt64), attempt: 1_000_000, want: time.Duration(math.MaxInt64)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &upstreamBridge{
				cfg: Config{
					ReconnectBaseBackoff: tc.base,
					ReconnectMaxBackoff:  tc.max,
				},
			}
			if got := b.reconnectBackoff(tc.attempt); got != tc.want {
				t.Fatalf("reconnectBackoff(%d) = %v, want %v", tc.attempt, got, tc.want)
			}
		})
	}
}

func TestDialAndSetupWithRetryNegativeMaxAttemptsAndNonRetryable(t *testing.T) {
	t.Run("negative_max_attempts_disables_retries", func(t *testing.T) {
		var dials atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dials.Add(1)
			http.Error(w, "down", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		var slept int
		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "test-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: -1,
			Sleep: func(_ context.Context, _ time.Duration) error {
				slept++
				return nil
			},
		}, make(chan outFrame, 16), make(chan outFrame, 8), writerDone)
		defer b.Close()

		if err := b.Speak(context.Background(), "en", DefaultVoice, "no retries", 0, 1); err == nil {
			t.Fatal("expected error with retries disabled")
		}
		if dials.Load() != 1 || slept != 0 {
			t.Fatalf("dials=%d slept=%d, want 1/0", dials.Load(), slept)
		}
		m := b.Metrics()
		if m.ReconnectAttempts != 0 || m.ReconnectFailures != 1 || m.State != StateError {
			t.Fatalf("unexpected metrics: %+v", m)
		}
	})

	t.Run("non_retryable_error_on_retry_stops_immediately", func(t *testing.T) {
		var dials atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := dials.Add(1)
			if n == 1 {
				http.Error(w, "transient", http.StatusServiceUnavailable)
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
			_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":403,"message":"forbidden"}}`))
		}))
		defer srv.Close()

		var slept []time.Duration
		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "test-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			MaxReconnectAttempts: 4,
			ReconnectBaseBackoff: 25 * time.Millisecond,
			ReconnectMaxBackoff:  200 * time.Millisecond,
			Sleep: func(_ context.Context, d time.Duration) error {
				slept = append(slept, d)
				return nil
			},
		}, make(chan outFrame, 16), make(chan outFrame, 8), writerDone)
		defer b.Close()

		err := b.Speak(context.Background(), "en", DefaultVoice, "stop on 403", 0, 2)
		if !isNonRetryableGeminiError(err) {
			t.Fatalf("expected non-retryable Gemini error, got %v", err)
		}
		if dials.Load() != 2 {
			t.Fatalf("dials = %d, want 2 (initial + 1 retry)", dials.Load())
		}
		if len(slept) != 1 || slept[0] != 25*time.Millisecond {
			t.Fatalf("slept = %v, want [25ms]", slept)
		}
		m := b.Metrics()
		if m.ReconnectAttempts != 1 || m.ReconnectFailures != 1 || m.State != StateError {
			t.Fatalf("unexpected metrics: %+v", m)
		}
	})
}

func TestDialAndSetupFastFailsOnMalformedAndBinaryFrames(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		// Alternating binary and malformed JSON frames exceeding maxInvalidSetupFrames.
		for i := range maxInvalidSetupFrames + 2 {
			if i%2 == 0 {
				_ = conn.Write(r.Context(), websocket.MessageBinary, []byte{0x01, 0x02})
			} else {
				_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{not-json`))
			}
		}
		// Keep socket open to prove fast-fail rather than waiting for 15s dial deadline.
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
		MaxReconnectAttempts: -1,
	}, make(chan outFrame, 16), make(chan outFrame, 8), writerDone)
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	err := b.Speak(ctx, "en", DefaultVoice, "malformed setup", 0, 1)
	if err == nil || !strings.Contains(err.Error(), "too many non-text or malformed frames") {
		t.Fatalf("expected malformed setup frame error, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("setup fast-fail took too long: %v", elapsed)
	}
	if got := b.Metrics().MalformedJSONFrames; got != maxInvalidSetupFrames {
		t.Fatalf("MalformedJSONFrames = %d, want %d", got, maxInvalidSetupFrames)
	}
}

func TestReadUpstreamLoopCountsMalformedJSONAndBinaryAndResetsCarry(t *testing.T) {
	oddChunk := base64.StdEncoding.EncodeToString([]byte{0x11, 0x22, 0x33})
	nextChunk := base64.StdEncoding.EncodeToString([]byte{0x44, 0x55})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		// 1. Odd PCM chunk emits [0x11,0x22] and carries 0x33.
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+oddChunk+`"}}]}}}`))
		// 2. Malformed JSON must increment MalformedJSONFrames and clear carry 0x33.
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"broken":`))
		// 3. Valid chunk immediately after must NOT be shifted by 0x33.
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+nextChunk+`"}}]}}}`))
		// 4. Unexpected binary frame must increment MalformedJSONFrames and not break loop.
		_ = c.Write(r.Context(), websocket.MessageBinary, []byte{0xBE, 0xEF})
		// 5. Turn completes cleanly.
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{
		APIKey:              "test-key",
		Endpoint:            "ws" + strings.TrimPrefix(srv.URL, "http"),
		IdleUpstreamTimeout: 5 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(context.Background(), "en", DefaultVoice, "carry reset", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	b.wg.Wait()

	var gotPCM []byte
	for len(audioCh) > 0 {
		gotPCM = append(gotPCM, (<-audioCh).data...)
	}
	wantPCM := []byte{0x11, 0x22, 0x44, 0x55}
	if !bytes.Equal(gotPCM, wantPCM) {
		t.Fatalf("got PCM = %x, want %x", gotPCM, wantPCM)
	}
	if m := b.Metrics(); m.MalformedJSONFrames != 2 {
		t.Fatalf("MalformedJSONFrames = %d, want 2 (metrics=%+v)", m.MalformedJSONFrames, m)
	}
}

func TestMaxReconnectAttemptsHardCap(t *testing.T) {
	svc := NewService(Config{MaxReconnectAttempts: 9999})
	defer svc.Close()
	if svc.cfg.MaxReconnectAttempts != MaxAllowedReconnectAttempts {
		t.Fatalf("NewService MaxReconnectAttempts = %d, want %d", svc.cfg.MaxReconnectAttempts, MaxAllowedReconnectAttempts)
	}

	var dials atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dials.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	writerDone := make(chan struct{})
	defer close(writerDone)
	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
		MaxReconnectAttempts: 9999,
		Sleep:                func(context.Context, time.Duration) error { return nil },
	}, make(chan outFrame, 64), make(chan outFrame, 8), writerDone)
	defer b.Close()

	// Also verify dialAndSetupWithRetry enforces the cap even if struct field was mutated directly.
	b.cfg.MaxReconnectAttempts = 500
	if err := b.Speak(context.Background(), "en", DefaultVoice, "capped", 0, 1); err == nil {
		t.Fatal("expected dial failure")
	}
	wantDials := int32(1 + MaxAllowedReconnectAttempts)
	if dials.Load() != wantDials {
		t.Fatalf("dials = %d, want %d", dials.Load(), wantDials)
	}
	if got := b.Metrics().ReconnectAttempts; got != uint64(MaxAllowedReconnectAttempts) {
		t.Fatalf("ReconnectAttempts = %d, want %d", got, MaxAllowedReconnectAttempts)
	}
}

func TestSendControlFrameForEpochSlowPathCancelledByEpochBump(t *testing.T) {
	ctrlCh := make(chan outFrame, 1)
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Saturate ctrlCh so the next epoch-scoped send enters the slow path.
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILL"}`)}

	b.mu.Lock()
	b.epoch = 5
	b.mu.Unlock()

	resCh := make(chan bool, 1)
	go func() {
		resCh <- b.sendStatusForEpoch("speaking", "stale", 5)
	}()

	// Give the sender a moment to enter the slow-path select, then bump the epoch
	// directly while keeping ctrlCh full so only <-epochCh can unblock it.
	time.Sleep(15 * time.Millisecond)
	b.mu.Lock()
	b.bumpEpochLocked()
	b.mu.Unlock()

	select {
	case ok := <-resCh:
		if ok {
			t.Fatal("expected epoch-superseded slow-path send to return false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("slow-path send did not unblock after epoch bump")
	}

	if got := b.Metrics().StaleFramesDropped; got != 1 {
		t.Fatalf("StaleFramesDropped = %d, want 1", got)
	}

	// Drain ctrlCh and verify the stale status frame was never enqueued.
	for len(ctrlCh) > 0 {
		raw := string((<-ctrlCh).data)
		if strings.Contains(raw, `"stale"`) {
			t.Fatalf("stale control frame leaked into ctrlCh: %s", raw)
		}
	}
}

func TestHandleWSIgnoresBinaryAndMalformedJSONFrames(t *testing.T) {
	signer, err := auth.NewSigner("ws-frame-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	svc := NewService(Config{APIKey: "test-key"})
	defer svc.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws/voice", svc.HandleWS(hub, signer))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/voice?room=" + room.Code + "&token=" + signer.SignHost(room.Code)
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close(websocket.StatusNormalClosure, "")

	if err := c.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02, 0x03}); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{malformed`)); err != nil {
		t.Fatalf("write malformed: %v", err)
	}
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"PING"}`)); err != nil {
		t.Fatalf("write PING: %v", err)
	}

	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read waiting for PONG: %v", err)
		}
		if strings.Contains(string(data), `"PONG"`) {
			return
		}
	}
}
