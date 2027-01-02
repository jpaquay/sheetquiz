package voice

import (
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
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestVoiceHardenR246HelpersPCMAndSanitization(t *testing.T) {
	// maxPCMChunkSize boundaries.
	for _, tc := range [][2]int{{0, DefaultMaxPCMFrameBytes}, {-4, DefaultMaxPCMFrameBytes}, {1, 2}, {2, 2}, {7, 6}, {8, 8}} {
		if got := maxPCMChunkSize(tc[0]); got != tc[1] {
			t.Errorf("maxPCMChunkSize(%d) = %d, want %d", tc[0], got, tc[1])
		}
	}

	// decodeBoundedPCM16 boundaries.
	if _, err := decodeBoundedPCM16(strings.Repeat("A", 5), 4); !errors.Is(err, errOversizedAudioFrame) {
		t.Fatalf("expected errOversizedAudioFrame, got %v", err)
	}
	if _, err := decodeBoundedPCM16("!!!not-base64!!!", 64); !errors.Is(err, errMalformedAudioFrame) {
		t.Fatalf("expected errMalformedAudioFrame, got %v", err)
	}
	if got, err := decodeBoundedPCM16(base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), 0); err != nil || len(got) != 4 {
		t.Fatalf("expected 4 decoded bytes, got len=%d err=%v", len(got), err)
	}

	// alignPCM16 odd-byte carry across sequential chunks.
	if a, c := alignPCM16(nil, nil); a != nil || c != nil {
		t.Fatalf("expected nil,nil for empty inputs")
	}
	var carry, emitted []byte
	for _, chunk := range [][]byte{{1}, {2, 3}, {4}, {5, 6, 7}, {8}} {
		var aligned []byte
		aligned, carry = alignPCM16(carry, chunk)
		emitted = append(emitted, aligned...)
	}
	if len(carry) != 0 || len(emitted) != 8 {
		t.Fatalf("expected 8 aligned bytes and empty carry, got len=%d carry=%v", len(emitted), carry)
	}
	for i := range 8 {
		if emitted[i] != byte(i+1) {
			t.Fatalf("emitted[%d] = %d, want %d", i, emitted[i], i+1)
		}
	}

	// sanitizeControlText rune truncation (multi-byte UTF-8 safe).
	if got := sanitizeControlText("  \x00éééé\x7f  ", 2); got != "éé" {
		t.Fatalf("expected 2 UTF-8 runes 'éé', got %q", got)
	}
	if sanitizeControlText("\x01\x02\x7f", 10) != "" {
		t.Fatalf("expected empty string when only control chars remain")
	}

	// isValidResumeHandle ASCII boundaries.
	if isValidResumeHandle("") || isValidResumeHandle("a b") || isValidResumeHandle("a\x7fb") || isValidResumeHandle(strings.Repeat("h", maxResumeHandleBytes+1)) {
		t.Fatalf("expected invalid resume handles rejected")
	}
	if !isValidResumeHandle("!~") || !isValidResumeHandle(strings.Repeat("h", maxResumeHandleBytes)) {
		t.Fatalf("expected printable ASCII boundary handles accepted")
	}

	// formatGeminiError & sanitizeClientVoiceError redaction.
	errWithCode := formatGeminiError(&geminiErrorPayload{Code: 429, Message: "rate\x00limit", Status: "RESOURCE_EXHAUSTED"})
	if !isNonRetryableGeminiError(errWithCode) || errWithCode.Error() != "gemini live error (429): ratelimit" {
		t.Fatalf("unexpected formatted error: %v", errWithCode)
	}
	if got := formatGeminiError(&geminiErrorPayload{}).Error(); got != "gemini live error: unknown upstream error" {
		t.Fatalf("unexpected empty error payload message: %q", got)
	}
	if got := sanitizeClientVoiceError(nil); got != "" {
		t.Fatalf("expected empty string for nil error, got %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error: quota exceeded")); got != "gemini live error: quota exceeded" {
		t.Fatalf("expected safe gemini error passed through, got %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error: bad key value")); got != "voice service temporarily unavailable" {
		t.Fatalf("expected error containing 'key' redacted, got %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error: http://upstream.example.test")); got != "voice service temporarily unavailable" {
		t.Fatalf("expected error containing 'http' redacted, got %q", got)
	}
}

func TestVoiceHardenR246BridgeBackpressureEpochAndReconnectMath(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	ctrlCh := make(chan outFrame, 1)
	audioCh := make(chan outFrame, 2)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{
		ReconnectBaseBackoff: 100 * time.Millisecond,
		ReconnectMaxBackoff:  500 * time.Millisecond,
		Clock:                func() time.Time { return now },
	}, ctrlCh, audioCh, writerDone)

	// reconnectBackoff overflow and boundary clamping.
	if got := b.reconnectBackoff(-5); got != 100*time.Millisecond {
		t.Fatalf("negative attempt backoff = %v, want 100ms", got)
	}
	if got := b.reconnectBackoff(1000); got != 500*time.Millisecond {
		t.Fatalf("large attempt backoff = %v, want 500ms", got)
	}
	bSame := newUpstreamBridge(Config{
		ReconnectBaseBackoff: time.Second,
		ReconnectMaxBackoff:  200 * time.Millisecond,
	}, nil, nil, writerDone)
	if got := bSame.reconnectBackoff(0); got != 200*time.Millisecond {
		t.Fatalf("base >= maxDelay backoff = %v, want 200ms", got)
	}

	// sendBinaryForEpoch: empty no-op, odd length dropped/malformed, oversized split into even chunks.
	b.sendBinaryForEpoch(nil, 0)
	b.sendBinaryForEpoch([]byte{1, 2, 3}, 0)
	big := make([]byte, 2*DefaultMaxPCMFrameBytes+4)
	b.sendBinaryForEpoch(big, 0)
	m := b.Metrics()
	if m.MalformedAudioFrames != 1 || m.EvictedAudioFrames != 1 || m.DroppedAudioFrames != 2 {
		t.Fatalf("unexpected backpressure/malformed metrics: %+v", m)
	}

	// drainAudioQueueLocked with negative clock delta clamps LastInterruptFlush to 0.
	b.clockFn = func() time.Time {
		now = now.Add(-time.Millisecond)
		return now
	}
	b.mu.Lock()
	drained := b.drainAudioQueueLocked()
	b.mu.Unlock()
	if drained != 2 || b.Metrics().LastInterruptFlush != 0 {
		t.Fatalf("expected 2 drained and flush 0, got drained=%d flush=%v", drained, b.Metrics().LastInterruptFlush)
	}
	b.clockFn = func() time.Time { return now }

	// Transitions ring buffer cap (128).
	b.mu.Lock()
	for i := range maxRecordedTransitions + 10 {
		if i%2 == 0 {
			b.transitionLocked(StateSpeaking)
		} else {
			b.transitionLocked(StateIdle)
		}
	}
	b.transitionLocked(StateSpeaking)
	b.transitionLocked(StateSpeaking) // idempotent self-transition
	b.transitionLocked(BridgeState("bogus"))
	b.mu.Unlock()
	if got := len(b.Transitions()); got != maxRecordedTransitions {
		t.Fatalf("expected %d recorded transitions, got %d", maxRecordedTransitions, got)
	}
	if b.Metrics().InvalidTransitions != 1 {
		t.Fatalf("expected 1 invalid transition, got %d", b.Metrics().InvalidTransitions)
	}

	// sendControlFrameForEpochCtx unblocks immediately when Stop() bumps a non-zero epoch.
	b.mu.Lock()
	b.epoch = 1
	epoch := b.epoch
	b.mu.Unlock()
	// Fill ctrlCh (cap 1).
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILL"}`)}
	done := make(chan bool, 1)
	go func() {
		done <- b.sendControlFrameForEpochCtx(context.Background(), outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"STALE"}`)}, epoch)
	}()
	time.Sleep(10 * time.Millisecond)
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		b.Stop()
	}()
	if sent := <-done; sent {
		t.Fatalf("expected blocked epoch-scoped control frame canceled on Stop()")
	}
	// Drain filler frame so Stop()'s INTERRUPTED control frame completes cleanly.
	<-ctrlCh
	<-stopDone
	if b.Metrics().StaleFramesDropped == 0 {
		t.Fatalf("expected StaleFramesDropped incremented")
	}

	// Drain INTERRUPTED and verify emitSpeakingStartForEpochCtx omits request_id when 0.
	<-ctrlCh
	b.emitSpeakingStartForEpochCtx(context.Background(), 3, "Puck", "en", 0, 0)
	f := <-ctrlCh
	var ev map[string]any
	if err := json.Unmarshal(f.data, &ev); err != nil {
		t.Fatalf("unmarshal SPEAKING_START: %v", err)
	}
	if _, exists := ev["request_id"]; exists {
		t.Fatalf("expected request_id omitted when 0, got %v", ev)
	}

	// Close() marks terminal state and rejects subsequent transitions.
	b.Close()
	b.mu.Lock()
	okClosed := b.transitionLocked(StateIdle)
	b.mu.Unlock()
	if okClosed || b.State() != StateClosed {
		t.Fatalf("StateClosed must remain terminal")
	}
	if b.sendAudioFrameForEpoch(outFrame{}, 0) {
		t.Fatalf("closed bridge must reject audio frames")
	}
	close(writerDone)
}

func TestVoiceHardenR246OfflineLoopbackUpstreamLifecycle(t *testing.T) {
	var connCount atomic.Int32
	var mode atomic.Int32 // 0=normal, 1=setup error, 2=malformed setup flood

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		n := connCount.Add(1)

		// Read setup frame.
		if _, _, err := c.Read(ctx); err != nil {
			return
		}
		switch mode.Load() {
		case 1:
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":400,"message":"bad setup"}}`))
			return
		case 2:
			for range maxInvalidSetupFrames {
				_ = c.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02})
			}
			return
		}

		if err := c.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
			return
		}

		for {
			_, _, err := c.Read(ctx)
			if err != nil {
				return
			}
			if n == 1 {
				// Exercise SessionResumptionUpdate (valid + invalid), GoAway, split odd PCM,
				// malformed/oversized base64 resetting carry, transcription, error, interrupted+turnComplete.
				frames := []struct {
					mt   websocket.MessageType
					body string
				}{
					{websocket.MessageText, `{"sessionResumptionUpdate":{"newHandle":"valid-handle-r246"}}`},
					{websocket.MessageText, `{"sessionResumptionUpdate":{"newHandle":"invalid handle with space"}}`},
					{websocket.MessageText, `{"goAway":{"timeLeft":"5s"}}`},
					{websocket.MessageText, `{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + base64.StdEncoding.EncodeToString([]byte{0x11}) + `"}}]}}}`},
					{websocket.MessageText, `{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + base64.StdEncoding.EncodeToString([]byte{0x22, 0x33}) + `"}}]}}}`},
					{websocket.MessageText, `{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"!!!bad!!!"}}]}}}`},
					{websocket.MessageBinary, "ignored"},
					{websocket.MessageText, `{"serverContent":{"outputTranscription":{"text":"hello r246"}}}`},
					{websocket.MessageText, `{"serverContent":{"interrupted":true,"turnComplete":true}}`},
				}
				for _, fr := range frames {
					_ = c.Write(ctx, fr.mt, []byte(fr.body))
				}
				continue
			}
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 64)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:               "test-api-key-r246",
		Model:                DefaultModel,
		Voice:                DefaultVoice,
		Endpoint:             wsURL,
		MaxReconnectAttempts: 2,
		ReconnectBaseBackoff: time.Millisecond,
		ReconnectMaxBackoff:  2 * time.Millisecond,
		IdleUpstreamTimeout:  5 * time.Second,
		Sleep:                func(context.Context, time.Duration) error { return nil },
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Turn 1 opens conn #1 and drives readUpstreamLoop through all edge frames.
	if err := b.Speak(context.Background(), "en", "Puck", "hello", 0, 1); err != nil {
		t.Fatalf("Speak turn 1: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for b.Metrics().InterruptCount == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	b.mu.Lock()
	gotHandle := b.resumeHandle
	b.mu.Unlock()
	if gotHandle != "valid-handle-r246" {
		t.Fatalf("expected valid resume handle retained and invalid ignored, got %q", gotHandle)
	}
	m := b.Metrics()
	if m.MalformedAudioFrames != 1 || m.MalformedJSONFrames != 1 {
		t.Fatalf("expected malformed audio=1 json=1, got %+v", m)
	}

	// Reuse conn #1 for turns 2..maxTurnsPerUpstreamConn, then force rotation on turn 7.
	for i := 2; i <= maxTurnsPerUpstreamConn; i++ {
		if err := b.Speak(context.Background(), "en", "Puck", "turn", i, int64(i)); err != nil {
			t.Fatalf("Speak turn %d: %v", i, err)
		}
		b.mu.Lock()
		b.turnActive = false
		b.mu.Unlock()
	}
	if got := connCount.Load(); got != 1 {
		t.Fatalf("expected single reused connection for %d turns, got %d", maxTurnsPerUpstreamConn, got)
	}
	if err := b.Speak(context.Background(), "en", "Puck", "rotate", 7, 7); err != nil {
		t.Fatalf("Speak turn 7: %v", err)
	}
	if got := connCount.Load(); got != 2 {
		t.Fatalf("expected connection rotation on turn 7, got %d conns", got)
	}

	// Setup returning Gemini API error fails fast without retries.
	bErr := newUpstreamBridge(Config{
		APIKey:               "test-api-key-r246",
		Endpoint:             wsURL,
		MaxReconnectAttempts: 3,
		Sleep:                func(context.Context, time.Duration) error { return nil },
	}, make(chan outFrame, 16), make(chan outFrame, 16), writerDone)
	defer bErr.Close()
	mode.Store(1)
	bErr.mu.Lock()
	bErr.resumeHandle = "stale-handle"
	bErr.mu.Unlock()
	if err := bErr.Speak(context.Background(), "en", "Puck", "err", 0, 1); !isNonRetryableGeminiError(err) {
		t.Fatalf("expected non-retryable gemini error, got %v", err)
	}
	if bErr.Metrics().ReconnectAttempts != 0 || bErr.State() != StateError {
		t.Fatalf("expected 0 retries and StateError, got metrics=%+v", bErr.Metrics())
	}
	bErr.mu.Lock()
	cleared := bErr.resumeHandle == ""
	bErr.mu.Unlock()
	if !cleared {
		t.Fatalf("expected resumeHandle cleared on non-retryable setup error")
	}

	// Malformed setup frame flood exhausts retries and increments ReconnectFailures.
	bFlood := newUpstreamBridge(Config{
		APIKey:               "test-api-key-r246",
		Endpoint:             wsURL,
		MaxReconnectAttempts: 1,
		Sleep:                func(context.Context, time.Duration) error { return nil },
	}, make(chan outFrame, 16), make(chan outFrame, 16), writerDone)
	defer bFlood.Close()
	mode.Store(2)
	if err := bFlood.Speak(context.Background(), "en", "Puck", "flood", 0, 1); err == nil || !strings.Contains(err.Error(), "too many") {
		t.Fatalf("expected malformed setup flood error, got %v", err)
	}
	if bFlood.Metrics().ReconnectAttempts != 1 || bFlood.Metrics().ReconnectFailures != 1 {
		t.Fatalf("expected 1 retry attempt and 1 failure, got %+v", bFlood.Metrics())
	}

	// Concurrent Metrics/State/Transitions/Stop under -race.
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 15 {
				_ = b.Metrics()
				_ = b.State()
				_ = b.Transitions()
			}
		}()
	}
	wg.Wait()
}

func TestVoiceHardenR246ServiceHTTPEdgesAndAuthenticateHost(t *testing.T) {
	var nilSvc *Service
	rr := httptest.NewRecorder()
	nilSvc.HandleStatus(rr, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for nil service status, got %d", rr.Code)
	}
	if err := nilSvc.acquireSlot("R1"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("expected errGlobalVoiceCapReached from nil acquireSlot, got %v", err)
	}
	nilSvc.releaseSlot("R1")

	// isAllowedWSOrigin edge cases.
	req := httptest.NewRequest(http.MethodGet, "http://host.example.test/ws/voice", nil)
	req.Header.Set("Origin", "https://sub.example.test")
	if !isAllowedWSOrigin(req, []string{"*", "*.example.test"}) {
		t.Fatalf("expected glob match while skipping wildcard *")
	}
	for _, badOrigin := range []string{"https://user@sub.example.test", "https://sub.example.test/path", "ftp://sub.example.test", "https://sub.example.test?a=1"} {
		req.Header.Set("Origin", badOrigin)
		if isAllowedWSOrigin(req, []string{"*.example.test"}) {
			t.Errorf("expected origin %q rejected", badOrigin)
		}
	}

	// authenticateHost precedence.
	signer, err := auth.NewSigner("r246-voice-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if _, _, ok := authenticateHost(nil, signer, "RM"); ok {
		t.Fatalf("expected nil request unauthenticated")
	}
	hostTok := signer.SignHost("RM")
	playerTok := signer.SignPlayer("RM", "p1")
	rHost := httptest.NewRequest(http.MethodGet, "/ws/voice?room=RM&token="+playerTok, nil)
	rHost.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if role, _, ok := authenticateHost(rHost, signer, "RM"); !ok || role != auth.RoleHost {
		t.Fatalf("expected host cookie to take precedence, got (%q,%v)", role, ok)
	}
	rPlayer := httptest.NewRequest(http.MethodGet, "/ws/voice?room=RM", nil)
	rPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if role, _, ok := authenticateHost(rPlayer, signer, "RM"); !ok || role != auth.RolePlayer {
		t.Fatalf("expected RolePlayer from player cookie, got (%q,%v)", role, ok)
	}

	// HandleWS pre-upgrade HTTP error paths.
	svcNoKey := NewService(Config{MaxConnsPerRoom: 1, MaxGlobalConns: 1})
	defer svcNoKey.Close()
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	rBadOrigin := httptest.NewRequest(http.MethodGet, "http://host.example.test/ws/voice?room=NOPE", nil)
	rBadOrigin.Header.Set("Origin", "https://evil.example.test")
	wBadOrigin := httptest.NewRecorder()
	svcNoKey.HandleWS(hub, signer)(wBadOrigin, rBadOrigin)
	if wBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got %d", wBadOrigin.Code)
	}
	wNilHub := httptest.NewRecorder()
	svcNoKey.HandleWS(nil, signer)(wNilHub, httptest.NewRequest(http.MethodGet, "/ws/voice?room=NOPE", nil))
	if wNilHub.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for nil hub, got %d", wNilHub.Code)
	}
}
