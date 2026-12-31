package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestStateMachineTransitionsAndClosedTerminalGuard(t *testing.T) {
	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	defer close(writerDone)

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	b := newUpstreamBridge(Config{
		Clock: func() time.Time { return now },
	}, ctrlCh, audioCh, writerDone)

	if b.State() != StateIdle {
		t.Fatalf("initial state = %s, want %s", b.State(), StateIdle)
	}

	b.mu.Lock()
	// Self-transition is a valid no-op.
	if !b.transitionLocked(StateIdle) {
		t.Fatal("self-transition idle->idle should succeed")
	}
	if got := len(b.transitions); got != 0 {
		t.Fatalf("self-transition should not record history, got %d", got)
	}
	// Walk valid full-duplex lifecycle.
	for _, next := range []BridgeState{StateSpeaking, StateInterrupted, StateResuming, StateSpeaking, StateReconnecting, StateError, StateIdle} {
		if !b.transitionLocked(next) {
			t.Fatalf("expected valid transition to %s from %s", next, b.state)
		}
	}
	// Invalid transition: error -> interrupted is intentionally rejected.
	if !b.transitionLocked(StateError) {
		t.Fatal("idle->error should succeed")
	}
	if b.transitionLocked(StateInterrupted) {
		t.Fatal("error->interrupted should be rejected")
	}
	b.mu.Unlock()

	if m := b.Metrics(); m.InvalidTransitions != 1 {
		t.Fatalf("InvalidTransitions = %d, want 1", m.InvalidTransitions)
	}

	b.Close()
	if b.State() != StateClosed {
		t.Fatalf("state after Close = %s, want %s", b.State(), StateClosed)
	}

	// Closed is strictly terminal: every outbound transition must be rejected.
	b.mu.Lock()
	for _, target := range []BridgeState{StateIdle, StateSpeaking, StateInterrupted, StateResuming, StateReconnecting, StateError} {
		if b.transitionLocked(target) {
			t.Fatalf("closed->%s must be rejected", target)
		}
	}
	b.mu.Unlock()
	if b.State() != StateClosed {
		t.Fatalf("closed state mutated to %s", b.State())
	}
	// Double Close and Stop after Close are safe no-ops.
	b.Close()
	b.Stop()
	if m := b.Metrics(); !m.Closed || m.State != StateClosed {
		t.Fatalf("unexpected metrics after Close: %+v", m)
	}
}

func TestMidSentenceBargeInFencesStaleFramesAndFlushesWithinSLA(t *testing.T) {
	stalePCM := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	freshPCM := []byte{0xCA, 0xFE, 0xBA, 0xBE}
	firstChunkSent := make(chan struct{}, 1)
	releaseStale := make(chan struct{})
	var connNum atomic.Int32

	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		myConn := connNum.Add(1)

		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))

		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		if myConn == 1 {
			msg := map[string]any{
				"serverContent": map[string]any{
					"modelTurn": map[string]any{
						"parts": []map[string]any{
							{"inlineData": map[string]any{"mimeType": "audio/pcm;rate=24000", "data": base64.StdEncoding.EncodeToString(stalePCM)}},
						},
					},
				},
			}
			raw, _ := json.Marshal(msg)
			for range 8 {
				_ = conn.Write(r.Context(), websocket.MessageText, raw)
			}
			select {
			case firstChunkSent <- struct{}{}:
			default:
			}
			<-releaseStale
			// Attempt to send trailing stale audio after interrupt.
			_ = conn.Write(r.Context(), websocket.MessageText, raw)
			for {
				if _, _, err := conn.Read(r.Context()); err != nil {
					return
				}
			}
		}

		// Second connection returns fresh turn audio + completion.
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
		_ = conn.Write(r.Context(), websocket.MessageText, raw)
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer mockGemini.Close()
	defer close(releaseStale)

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 256)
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

	if err := b.Speak(ctx, "en", DefaultVoice, "First long sentence", 0, 1); err != nil {
		t.Fatalf("Speak 1: %v", err)
	}
	<-firstChunkSent

	// Wait until at least one stale frame is buffered in audioCh (bounded poll with short deadline).
	waitDeadline := time.Now().Add(time.Second)
	for len(audioCh) == 0 && time.Now().Before(waitDeadline) {
		runtime.Gosched()
	}
	if len(audioCh) == 0 {
		t.Fatal("expected stale audio frames queued before interrupt")
	}

	// Explicit Stop must flush queued audio well under 150ms SLA.
	flushStart := time.Now()
	b.Stop()
	flushElapsed := time.Since(flushStart)
	if flushElapsed >= DefaultInterruptFlushSLA {
		t.Fatalf("Stop flush took %v, exceeds SLA %v", flushElapsed, DefaultInterruptFlushSLA)
	}
	if len(audioCh) != 0 {
		t.Fatalf("audioCh not drained on Stop: len=%d", len(audioCh))
	}
	if b.State() != StateIdle {
		t.Fatalf("state after Stop = %s, want %s", b.State(), StateIdle)
	}

	// Unblock stale frames and ensure stale epoch frames are fenced.
	releaseStale <- struct{}{}
	b.mu.Lock()
	staleEpoch := b.epoch - 1
	b.mu.Unlock()
	if b.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: stalePCM}, staleEpoch) {
		t.Fatal("stale-epoch audio frame must be dropped")
	}

	// Start turn 2 and verify only fresh PCM arrives.
	if err := b.Speak(ctx, "en", DefaultVoice, "Second fresh sentence", 1, 2); err != nil {
		t.Fatalf("Speak 2: %v", err)
	}

	var gotPCM []byte
	var gotComplete bool
	for !gotComplete {
		select {
		case f := <-audioCh:
			if f.msgType == websocket.MessageBinary {
				if bytes.Equal(f.data, stalePCM) {
					t.Fatal("leaked stale PCM frame after barge-in")
				}
				gotPCM = append(gotPCM, f.data...)
			}
		case f := <-ctrlCh:
			if strings.Contains(string(f.data), `"TURN_COMPLETE"`) {
				gotComplete = true
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for turn 2 completion")
		}
	}
	// Drain any remaining fresh PCM frames that raced with ctrlCh.
	for len(audioCh) > 0 {
		f := <-audioCh
		if f.msgType == websocket.MessageBinary {
			if bytes.Equal(f.data, stalePCM) {
				t.Fatal("leaked stale PCM frame in trailing audioCh")
			}
			gotPCM = append(gotPCM, f.data...)
		}
	}
	if !bytes.Equal(gotPCM, freshPCM) {
		t.Fatalf("got PCM %v, want %v", gotPCM, freshPCM)
	}

	m := b.Metrics()
	if m.DrainedAudioFrames == 0 {
		t.Fatalf("expected DrainedAudioFrames > 0, got %+v", m)
	}
	if m.StaleFramesDropped == 0 {
		t.Fatalf("expected StaleFramesDropped > 0, got %+v", m)
	}
	if m.LastInterruptFlush >= DefaultInterruptFlushSLA {
		t.Fatalf("LastInterruptFlush %v exceeds SLA %v", m.LastInterruptFlush, DefaultInterruptFlushSLA)
	}
	// Verify transition path included idle -> speaking -> interrupted -> idle -> speaking.
	transitions := b.Transitions()
	var sawSpeak, sawInterrupt, sawIdleAfterInterrupt bool
	for _, tr := range transitions {
		if tr.From == StateIdle && tr.To == StateSpeaking {
			sawSpeak = true
		}
		if tr.From == StateSpeaking && tr.To == StateInterrupted {
			sawInterrupt = true
		}
		if sawInterrupt && tr.From == StateInterrupted && tr.To == StateIdle {
			sawIdleAfterInterrupt = true
		}
	}
	if !sawSpeak || !sawInterrupt || !sawIdleAfterInterrupt {
		t.Fatalf("missing expected transitions in %+v", transitions)
	}
}

func TestConcurrentRapidMultiInterruptsAreRaceFreeAndIdempotent(t *testing.T) {
	ctrlCh := make(chan outFrame, 256)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Seed audioCh so concurrent interrupts race with frame producers.
	for i := range 8 {
		b.sendBinary([]byte{byte(i), 0x01})
	}

	var wg sync.WaitGroup
	const workers = 12
	const iters = 10
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				if (id+i)%2 == 0 {
					b.Stop()
				} else {
					b.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: []byte{0x01, 0x02}}, 1)
				}
			}
		}(w)
	}
	wg.Wait()

	if b.State() != StateIdle {
		t.Fatalf("state after concurrent interrupts = %s, want %s", b.State(), StateIdle)
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected audioCh empty after interrupts, got len=%d", len(audioCh))
	}
	m := b.Metrics()
	if m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions, got %d", m.InvalidTransitions)
	}
	if m.InterruptCount != (workers*iters)/2 {
		t.Fatalf("InterruptCount = %d, want %d", m.InterruptCount, (workers*iters)/2)
	}
	if m.Epoch < m.InterruptCount {
		t.Fatalf("Epoch = %d should be >= InterruptCount %d", m.Epoch, m.InterruptCount)
	}
}

func TestSlowConsumerBackpressureEvictsOldestAndPrioritizesControlFrames(t *testing.T) {
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 3)
	writerDone := make(chan struct{})

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)

	// Push 5 sequential PCM frames into a capacity-3 audioCh without reading.
	// Frames 1 and 2 must be evicted; frames 3, 4, 5 must remain in order.
	for i := byte(1); i <= 5; i++ {
		if !b.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: []byte{i, i}}, 0) {
			t.Fatalf("sendAudioFrame %d unexpectedly failed", i)
		}
	}

	m := b.Metrics()
	if m.EvictedAudioFrames != 2 || m.DroppedAudioFrames != 2 {
		t.Fatalf("evicted=%d dropped=%d, want 2/2", m.EvictedAudioFrames, m.DroppedAudioFrames)
	}
	if len(audioCh) != 3 {
		t.Fatalf("audioCh len = %d, want 3", len(audioCh))
	}

	// Control frames must still enqueue without dropping or blocking.
	b.sendControlJSON(map[string]string{"type": "SPEAKING_START"})
	b.sendControlJSON(map[string]string{"type": "INTERRUPTED"})
	b.sendControlJSON(map[string]string{"type": "ERROR", "error": "test"})
	if len(ctrlCh) != 3 {
		t.Fatalf("ctrlCh len = %d, want 3", len(ctrlCh))
	}

	// Verify oldest frames (1, 2) were evicted and newest (3, 4, 5) preserved.
	var remaining []byte
	for len(audioCh) > 0 {
		f := <-audioCh
		remaining = append(remaining, f.data[0])
	}
	if !bytes.Equal(remaining, []byte{3, 4, 5}) {
		t.Fatalf("remaining audio frame order = %v, want [3 4 5]", remaining)
	}

	// Fill audioCh again and confirm Close() drains and never deadlocks.
	for i := range 3 {
		b.sendBinary([]byte{byte(i), 0xAA})
	}
	closeDone := make(chan struct{})
	go func() {
		b.Close()
		close(writerDone)
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(time.Second):
		t.Fatal("Close() deadlocked with full audioCh")
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected audioCh drained on Close, got len=%d", len(audioCh))
	}
}

func TestReconnectWithResumeHandleAndFakeBackoffClock(t *testing.T) {
	var attempts atomic.Int32
	var gotResumeHandle string
	var mu sync.Mutex
	releaseTurnComplete := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTurnComplete) }) }

	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			// Simulate transient upstream unavailability for the first 2 attempts.
			http.Error(w, "temporary outage", http.StatusServiceUnavailable)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		_, setupRaw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var probe struct {
			Setup struct {
				SessionResumption struct {
					Handle string `json:"handle"`
				} `json:"sessionResumption"`
			} `json:"setup"`
		}
		if json.Unmarshal(setupRaw, &probe) == nil {
			mu.Lock()
			gotResumeHandle = probe.Setup.SessionResumption.Handle
			mu.Unlock()
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		select {
		case <-releaseTurnComplete:
		case <-r.Context().Done():
			return
		}
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		for {
			if _, _, err := conn.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer mockGemini.Close()
	defer release()

	fakeTime := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		Model:                DefaultModel,
		Voice:                DefaultVoice,
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 100 * time.Millisecond,
		ReconnectMaxBackoff:  300 * time.Millisecond,
		Clock:                func() time.Time { return fakeTime },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			fakeTime = fakeTime.Add(d)
			return nil
		},
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Seed a resume handle and matching active lang/voice so Speak attempts session resumption.
	b.mu.Lock()
	b.activeLang = "en"
	b.activeVoice = DefaultVoice
	b.resumeHandle = "resume-abc-123"
	b.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := b.Speak(ctx, "en", DefaultVoice, "Resume narration", 0, 1); err != nil {
		t.Fatalf("Speak resume failed: %v", err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("attempts = %d, want 3", attempts.Load())
	}
	// Backoff schedule for 2 retries: 100ms, 200ms (zero real sleeps).
	if len(slept) != 2 || slept[0] != 100*time.Millisecond || slept[1] != 200*time.Millisecond {
		t.Fatalf("unexpected backoff schedule: %v", slept)
	}
	mu.Lock()
	rh := gotResumeHandle
	mu.Unlock()
	if rh != "resume-abc-123" {
		t.Fatalf("upstream setup resume handle = %q, want resume-abc-123", rh)
	}
	m := b.Metrics()
	if m.ReconnectAttempts != 2 || m.ReconnectSuccesses != 1 || m.ReconnectFailures != 0 {
		t.Fatalf("unexpected reconnect metrics: %+v", m)
	}
	if m.State != StateSpeaking {
		t.Fatalf("state after resume = %s, want %s", m.State, StateSpeaking)
	}

	// Verify state history traversed resuming and reconnecting cleanly.
	var sawResuming, sawReconnecting bool
	for _, tr := range b.Transitions() {
		if tr.To == StateResuming {
			sawResuming = true
		}
		if tr.To == StateReconnecting {
			sawReconnecting = true
		}
	}
	if !sawResuming || !sawReconnecting {
		t.Fatalf("expected resuming & reconnecting transitions, got %+v", b.Transitions())
	}

	// Release turnComplete and verify the bridge returns to idle cleanly.
	release()
	var gotTurnComplete bool
	for !gotTurnComplete {
		select {
		case f := <-ctrlCh:
			if strings.Contains(string(f.data), `"TURN_COMPLETE"`) {
				gotTurnComplete = true
			}
		case <-ctx.Done():
			t.Fatal("timed out waiting for TURN_COMPLETE after resume")
		}
	}
	if got := b.State(); got != StateIdle {
		t.Fatalf("state after turn complete = %s, want %s", got, StateIdle)
	}
}

func TestReconnectExhaustedBudgetAndContextCancelTransitionCleanly(t *testing.T) {
	var attempts atomic.Int32
	mockGemini := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer mockGemini.Close()

	var slept []time.Duration
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 50 * time.Millisecond,
		ReconnectMaxBackoff:  120 * time.Millisecond,
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	err := b.Speak(context.Background(), "en", DefaultVoice, "Will fail", 0, 1)
	if err == nil {
		t.Fatal("expected error when reconnect budget exhausted")
	}
	// Initial attempt + 3 retries = 4 total dials.
	if attempts.Load() != 4 {
		t.Fatalf("attempts = %d, want 4", attempts.Load())
	}
	// Exponential backoff capped at 120ms: 50ms, 100ms, 120ms.
	if len(slept) != 3 || slept[0] != 50*time.Millisecond || slept[1] != 100*time.Millisecond || slept[2] != 120*time.Millisecond {
		t.Fatalf("unexpected capped backoff schedule: %v", slept)
	}
	m := b.Metrics()
	if m.State != StateError || m.ReconnectAttempts != 3 || m.ReconnectFailures != 1 {
		t.Fatalf("unexpected exhausted metrics: %+v", m)
	}

	// Stop from error recovers cleanly to idle.
	b.Stop()
	if b.State() != StateIdle {
		t.Fatalf("state after Stop from error = %s, want %s", b.State(), StateIdle)
	}

	// Context cancellation during backoff aborts immediately and leaves state idle.
	ctx, cancel := context.WithCancel(context.Background())
	b2 := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 50 * time.Millisecond,
		Sleep: func(c context.Context, _ time.Duration) error {
			cancel()
			return c.Err()
		},
	}, make(chan outFrame, 16), make(chan outFrame, 8), make(chan struct{}))
	defer b2.Close()

	if err := b2.Speak(ctx, "en", DefaultVoice, "Cancel me", 0, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if b2.State() != StateIdle {
		t.Fatalf("state after canceled backoff = %s, want %s", b2.State(), StateIdle)
	}
}

func TestZeroGoroutineLeakOnCloseStopAndCancel(t *testing.T) {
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
	wsURL := "ws" + strings.TrimPrefix(mockGemini.URL, "http")

	runtime.GC()
	baseline := runtime.NumGoroutine()

	for range 5 {
		ctrlCh := make(chan outFrame, 32)
		audioCh := make(chan outFrame, 32)
		writerDone := make(chan struct{})
		b := newUpstreamBridge(Config{
			APIKey:   "test-key",
			Endpoint: wsURL,
			Model:    DefaultModel,
			Voice:    DefaultVoice,
		}, ctrlCh, audioCh, writerDone)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := b.Speak(ctx, "en", DefaultVoice, "leak check", 0, 1); err != nil {
			cancel()
			b.Close()
			close(writerDone)
			t.Fatalf("Speak: %v", err)
		}
		b.Stop()
		cancel()
		b.Close()
		close(writerDone)
	}

	// Wait briefly (bounded Gosched loop, no arbitrary long sleep) for closed HTTP sockets to reap.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseline+2 {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("goroutine leak detected: baseline=%d final=%d", baseline, runtime.NumGoroutine())
}

func TestStateMachineRejectsMalformedStatesAndDefaultSleepCancelPrecedence(t *testing.T) {
	if isValidState("") || isValidState("bogus") {
		t.Fatal("empty/unknown state must be invalid")
	}
	if isValidTransition("bogus", "bogus") {
		t.Fatal("self-transition on unknown state must be rejected")
	}
	if isValidTransition(StateIdle, "bogus") || isValidTransition(StateIdle, "") {
		t.Fatal("transition to unknown/empty state must be rejected")
	}
	if isValidTransition(StateClosed, StateClosed) {
		t.Fatal("closed->closed transition must not be valid in transition table")
	}

	b := newUpstreamBridge(Config{}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))
	b.mu.Lock()
	if b.transitionLocked("bogus") || b.transitionLocked("") {
		t.Fatal("bridge must reject malformed target states")
	}
	if b.state != StateIdle {
		t.Fatalf("bridge state mutated to %q", b.state)
	}
	// Corrupt state directly to ensure self-transition guard rejects unknown states too.
	b.state = "bogus"
	if b.transitionLocked("bogus") {
		t.Fatal("self-transition on corrupted unknown state must be rejected")
	}
	b.state = StateIdle
	b.mu.Unlock()
	if got := b.Metrics().InvalidTransitions; got != 3 {
		t.Fatalf("InvalidTransitions = %d, want 3", got)
	}
	// Double Close remains idempotent with zero extra invalid transitions.
	b.Close()
	b.Close()
	if got := b.Metrics().InvalidTransitions; got != 3 {
		t.Fatalf("double Close incremented InvalidTransitions to %d", got)
	}

	// Already-canceled context takes deterministic precedence over duration in defaultSleep.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctx, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("defaultSleep canceled = %v, want context.Canceled", err)
	}
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Fatalf("defaultSleep zero duration = %v, want nil", err)
	}
	if err := defaultSleep(nil, 0); err != nil {
		t.Fatalf("defaultSleep nil ctx zero duration = %v, want nil", err)
	}
}

func TestVoiceEpochFencedDialAndSpeakingStartAndMalformedUpstreamEvents(t *testing.T) {
	// 1. formatGeminiError strips control chars and bounds length.
	longMsg := strings.Repeat("a", maxGeminiErrorMsgRunes+100) + "\r\n\x1b[31mINJECT"
	errMsg := formatGeminiError(&geminiErrorPayload{Code: 500, Message: longMsg}).Error()
	if strings.ContainsAny(errMsg, "\r\n\x1b") {
		t.Fatalf("formatGeminiError leaked control chars: %q", errMsg)
	}
	if len(errMsg) > maxGeminiErrorMsgRunes+64 {
		t.Fatalf("formatGeminiError exceeded length bound: len=%d", len(errMsg))
	}

	// 2. isValidResumeHandle rejects empty, control chars, whitespace, and oversized handles.
	if isValidResumeHandle("") || isValidResumeHandle("bad\nhandle") || isValidResumeHandle("bad handle") || isValidResumeHandle(strings.Repeat("x", maxResumeHandleBytes+1)) {
		t.Fatal("invalid resume handles must be rejected")
	}
	if !isValidResumeHandle("valid-handle_123.abc") {
		t.Fatal("valid resume handle rejected")
	}

	// 3. Stale-epoch emitSpeakingStartForEpoch and dialAndSetupForEpoch drop stale control frames.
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
		// Emit malformed upstream resume handle + malformed JSON null + error with control chars.
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"bad\r\nhandle"}}`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`null`))
		_ = conn.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":502,"message":"boom\r\nfake"}}`))
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}))
	defer mockGemini.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:              "test-key",
		Endpoint:            "ws" + strings.TrimPrefix(mockGemini.URL, "http"),
		Model:               DefaultModel,
		Voice:               DefaultVoice,
		IdleUpstreamTimeout: 3 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.epoch = 5
	b.mu.Unlock()

	b.emitSpeakingStartForEpoch(0, DefaultVoice, "en", 1, 4)
	if len(ctrlCh) != 0 {
		t.Fatalf("stale SPEAKING_START leaked: %d frames", len(ctrlCh))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	staleConn, err := b.dialAndSetupForEpoch(ctx, "en", DefaultVoice, "", 4)
	if err != nil {
		t.Fatalf("dialAndSetupForEpoch: %v", err)
	}
	_ = staleConn.CloseNow()
	if len(ctrlCh) != 0 {
		t.Fatalf("stale STATUS:connected leaked from dialAndSetupForEpoch: %s", string((<-ctrlCh).data))
	}

	// Valid turn receives malformed resume handle (ignored), JSON null (ignored), and sanitized error.
	if err := b.Speak(ctx, "en", DefaultVoice, "Malformed test", 0, 9); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	b.wg.Wait()

	b.mu.Lock()
	rh := b.resumeHandle
	lastErr := b.lastError
	b.mu.Unlock()
	if rh != "" {
		t.Fatalf("expected invalid resume handle to be ignored, got %q", rh)
	}
	if strings.ContainsAny(lastErr, "\r\n") || !strings.Contains(lastErr, "boomfake") {
		t.Fatalf("expected sanitized lastError without CR/LF, got %q", lastErr)
	}
}

func TestStateMachineExhaustiveMatrixNilErrorsAndConcurrentCloseRace(t *testing.T) {
	// 1. Exhaustive 7x7 transition matrix check.
	allStates := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}
	for _, from := range allStates {
		if !isValidState(from) {
			t.Fatalf("expected %s to be valid", from)
		}
		for _, to := range allStates {
			got := isValidTransition(from, to)
			want := from != StateClosed && (from == to || validStateTransitions[from][to])
			if got != want {
				t.Fatalf("isValidTransition(%s, %s) = %v, want %v", from, to, got, want)
			}
		}
	}

	// 2. geminiAPIError nil receiver and typed-nil isNonRetryableGeminiError safety.
	var nilAPI *geminiAPIError
	if nilAPI.Error() != "" {
		t.Fatalf("expected empty string from nil geminiAPIError.Error(), got %q", nilAPI.Error())
	}
	if isNonRetryableGeminiError(nil) {
		t.Fatal("nil error must not be treated as non-retryable geminiAPIError")
	}
	if isNonRetryableGeminiError(nilAPI) {
		t.Fatal("typed-nil *geminiAPIError must not match isNonRetryableGeminiError")
	}
	if isNonRetryableGeminiError(errors.New("transient")) {
		t.Fatal("generic error must not match isNonRetryableGeminiError")
	}
	realAPI := &geminiAPIError{msg: "bad request"}
	if !isNonRetryableGeminiError(realAPI) {
		t.Fatal("real *geminiAPIError must match isNonRetryableGeminiError")
	}

	// 3. Concurrent Close() racing with in-flight Speak() backoff, Stop(), Metrics(), Transitions(), and frame writes under -race.
	mockDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer mockDown.Close()

	enteredSleep := make(chan struct{}, 1)
	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:               "test-key",
		Endpoint:             "ws" + strings.TrimPrefix(mockDown.URL, "http"),
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: 5 * time.Second,
		Sleep: func(ctx context.Context, _ time.Duration) error {
			select {
			case enteredSleep <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}, ctrlCh, audioCh, writerDone)

	speakDone := make(chan error, 1)
	go func() {
		speakDone <- b.Speak(context.Background(), "en", DefaultVoice, "racing close", 0, 1)
	}()
	select {
	case <-enteredSleep:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Speak to enter reconnect backoff")
	}

	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 6 {
				case 0:
					b.Close()
				case 1:
					b.Stop()
				case 2:
					_ = b.State()
				case 3:
					_ = b.Metrics()
				case 4:
					_ = b.Transitions()
				case 5:
					b.sendAudioFrameForEpoch(outFrame{msgType: websocket.MessageBinary, data: []byte{0x01, 0x02}}, 0)
				}
			}
		}(g)
	}
	wg.Wait()

	select {
	case <-speakDone:
	case <-time.After(3 * time.Second):
		t.Fatal("Speak did not unblock after concurrent Close")
	}

	if b.State() != StateClosed {
		t.Fatalf("final state = %s, want %s", b.State(), StateClosed)
	}
	m := b.Metrics()
	if !m.Closed {
		t.Fatal("expected Metrics().Closed == true")
	}
	if m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions during concurrent close race, got %d", m.InvalidTransitions)
	}
	if len(audioCh) != 0 {
		t.Fatalf("expected drained audioCh after Close, got len=%d", len(audioCh))
	}
}
