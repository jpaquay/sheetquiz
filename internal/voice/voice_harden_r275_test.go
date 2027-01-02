package voice

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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

type r275MultiErr struct{ errs []error }

func (e r275MultiErr) Error() string   { return "multi" }
func (e r275MultiErr) Unwrap() []error { return e.errs }

type r275CustomAsErr struct{ nilTarget bool }

func (e r275CustomAsErr) Error() string { return "custom-as" }
func (e r275CustomAsErr) As(target any) bool {
	p, ok := target.(**geminiAPIError)
	if !ok {
		return false
	}
	if e.nilTarget {
		*p = nil
		return true
	}
	*p = &geminiAPIError{msg: "gemini live error: non-retryable"}
	return true
}

func TestVoiceHardenR275ErrorUnwrapDepthStateRingAndBackoffOverflow(t *testing.T) {
	t.Run("isNonRetryableGeminiError handles nil multi-error custom As and depth limit", func(t *testing.T) {
		var typedNil *geminiAPIError
		if isNonRetryableGeminiError(nil) || isNonRetryableGeminiError(typedNil) {
			t.Fatal("nil and typed-nil geminiAPIError must be retryable")
		}
		if !isNonRetryableGeminiError(fmt.Errorf("wrap: %w", &geminiAPIError{msg: "stop"})) {
			t.Fatal("wrapped geminiAPIError must be non-retryable")
		}
		if !isNonRetryableGeminiError(r275MultiErr{errs: []error{errors.New("a"), &geminiAPIError{msg: "b"}}}) {
			t.Fatal("multi-error containing geminiAPIError must be non-retryable")
		}
		if isNonRetryableGeminiError(r275CustomAsErr{nilTarget: true}) {
			t.Fatal("custom As returning nil pointer must not be treated as non-retryable")
		}
		if !isNonRetryableGeminiError(r275CustomAsErr{nilTarget: false}) {
			t.Fatal("custom As returning non-nil pointer must be non-retryable")
		}

		// Depth exactly maxErrorUnwrapDepth (64) resolves; 65 stops safely.
		at64 := error(&geminiAPIError{msg: "deep"})
		for range maxErrorUnwrapDepth {
			at64 = fmt.Errorf("w: %w", at64)
		}
		if !isNonRetryableGeminiError(at64) {
			t.Fatal("expected depth 64 to resolve")
		}
		at65 := fmt.Errorf("w: %w", at64)
		if isNonRetryableGeminiError(at65) {
			t.Fatal("expected depth 65 to stop at maxErrorUnwrapDepth")
		}
	})

	t.Run("transitionLocked ring cap closed terminal and backoff overflow guard", func(t *testing.T) {
		b := newUpstreamBridge(Config{
			ReconnectBaseBackoff: math.MaxInt64 / 2,
			ReconnectMaxBackoff:  math.MaxInt64,
		}, make(chan outFrame, 8), make(chan outFrame, 8), make(chan struct{}))

		if got := b.reconnectBackoff(-3); got != math.MaxInt64/2 {
			t.Fatalf("negative attempt backoff got %v", got)
		}
		if got := b.reconnectBackoff(5); got != math.MaxInt64 {
			t.Fatalf("overflow backoff got %v, want MaxInt64", got)
		}

		b.mu.Lock()
		for range maxRecordedTransitions + 10 {
			b.transitionLocked(StateSpeaking)
			b.transitionLocked(StateIdle)
		}
		b.transitionLocked(StateClosed)
		if !b.transitionLocked(StateClosed) {
			t.Fatal("StateClosed self-transition should be idempotent no-op")
		}
		if b.transitionLocked(StateIdle) {
			t.Fatal("StateClosed -> StateIdle must be rejected")
		}
		if b.transitionLocked(BridgeState("unknown")) {
			t.Fatal("unknown state must be rejected")
		}
		b.mu.Unlock()

		if len(b.Transitions()) != maxRecordedTransitions {
			t.Fatalf("transition ring len=%d, want %d", len(b.Transitions()), maxRecordedTransitions)
		}
		if m := b.Metrics(); m.InvalidTransitions != 2 || m.State != StateClosed {
			t.Fatalf("unexpected metrics: %+v", m)
		}
	})

	t.Run("Service allowTurn evicts stale buckets and caps roomTurns at 512", func(t *testing.T) {
		now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		svc := NewService(Config{
			TurnBurst:    2,
			TurnInterval: 10 * time.Second,
			Clock:        func() time.Time { return now },
		})
		defer svc.Close()

		for i := range 520 {
			code := fmt.Sprintf("R%03d", i)
			if !svc.allowTurn(code) {
				t.Fatalf("first turn for %s should be allowed", code)
			}
			now = now.Add(time.Second)
		}
		svc.roomMu.Lock()
		size := len(svc.roomTurns)
		svc.roomMu.Unlock()
		if size > 512 {
			t.Fatalf("roomTurns exceeded 512 cap: %d", size)
		}

		// Exhaust burst (TurnBurst=2) and verify 3rd turn is rate limited until refill.
		if !svc.allowTurn("BURST") {
			t.Fatal("turn 1 should pass")
		}
		if !svc.allowTurn("BURST") {
			t.Fatal("turn 2 should pass")
		}
		if svc.allowTurn("BURST") {
			t.Fatal("turn 3 should be rate limited")
		}
		now = now.Add(10 * time.Second)
		if !svc.allowTurn("BURST") {
			t.Fatal("turn after interval refill should pass")
		}
	})
}

func TestVoiceHardenR275ControlQueueEpochUnblockBinarySplitAndResumeHandle(t *testing.T) {
	t.Run("sendControlFrameForEpochCtx unblocks on epoch bump and writerDone", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 4)
		writerDone := make(chan struct{})
		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		// Fill ctrlCh so next send takes slow path.
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"fill":true}`)}

		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if b.sendControlFrameForEpochCtx(canceledCtx, outFrame{msgType: websocket.MessageText, data: []byte("{}")}, b.epoch) {
			t.Fatal("pre-canceled ctx must return false")
		}

		// Epoch-scoped blocked sender unblocks immediately on Stop() epoch bump,
		// while Stop()'s own unscoped INTERRUPTED frame waits for ctrlCh drain or writerDone close.
		b.mu.Lock()
		b.epoch = 1
		epoch := b.epoch
		b.mu.Unlock()
		done := make(chan bool, 1)
		go func() {
			done <- b.sendControlFrameForEpochCtx(t.Context(), outFrame{msgType: websocket.MessageText, data: []byte(`{"stale":true}`)}, epoch)
		}()
		time.Sleep(15 * time.Millisecond)
		stopDone := make(chan struct{})
		go func() {
			defer close(stopDone)
			b.Stop()
		}()
		select {
		case got := <-done:
			if got {
				t.Fatal("superseded epoch control frame must return false")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("epoch-scoped sender did not unblock on Stop()")
		}
		if b.Metrics().StaleFramesDropped == 0 {
			t.Fatal("expected stale frame drop counted")
		}

		// Closing writerDone unblocks both Stop()'s unscoped INTERRUPTED send and another unscoped sender.
		done2 := make(chan bool, 1)
		go func() {
			done2 <- b.sendControlFrameForEpochCtx(t.Context(), outFrame{msgType: websocket.MessageText, data: []byte(`{"unscoped":true}`)}, 0)
		}()
		time.Sleep(15 * time.Millisecond)
		close(writerDone)
		select {
		case <-stopDone:
		case <-time.After(2 * time.Second):
			t.Fatal("Stop() did not unblock on writerDone close")
		}
		select {
		case got := <-done2:
			if got {
				t.Fatal("sender must return false when writerDone closes")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("unscoped sender did not unblock on writerDone close")
		}
	})

	t.Run("sendBinaryForEpoch splits large PCM and rejects odd frames", func(t *testing.T) {
		audioCh := make(chan outFrame, 8)
		b := newUpstreamBridge(Config{}, make(chan outFrame, 4), audioCh, make(chan struct{}))
		defer b.Close()

		b.sendBinaryForEpoch(nil, 0)
		b.sendBinaryForEpoch([]byte{1, 2, 3}, 0)
		if m := b.Metrics(); m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 1 {
			t.Fatalf("odd PCM metrics mismatch: %+v", m)
		}

		large := bytes.Repeat([]byte{0x11, 0x22}, (DefaultMaxPCMFrameBytes/2)+5)
		b.sendBinaryForEpoch(large, 0)
		if len(audioCh) != 2 {
			t.Fatalf("expected 2 split PCM chunks, got %d", len(audioCh))
		}
		f1 := <-audioCh
		f2 := <-audioCh
		if len(f1.data) != DefaultMaxPCMFrameBytes || len(f2.data) != 10 {
			t.Fatalf("unexpected chunk sizes: %d, %d", len(f1.data), len(f2.data))
		}

		for _, tc := range []struct{ in, want int }{
			{0, DefaultMaxPCMFrameBytes}, {-1, DefaultMaxPCMFrameBytes}, {1, 2}, {2, 2}, {3, 2}, {65535, 65534}, {65536, 65536},
		} {
			if got := maxPCMChunkSize(tc.in); got != tc.want {
				t.Fatalf("maxPCMChunkSize(%d) = %d, want %d", tc.in, got, tc.want)
			}
		}
	})

	t.Run("decodeBoundedPCM16 and alignPCM16 preserve byte continuity across odd chunks", func(t *testing.T) {
		exact := base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4})
		if _, err := decodeBoundedPCM16(exact, len(exact)); err != nil {
			t.Fatalf("exact base64 len failed: %v", err)
		}
		if _, err := decodeBoundedPCM16(exact, len(exact)-1); !errors.Is(err, errOversizedAudioFrame) {
			t.Fatalf("expected errOversizedAudioFrame, got %v", err)
		}
		if _, err := decodeBoundedPCM16("!!!not-base64!!!", 0); !errors.Is(err, errMalformedAudioFrame) {
			t.Fatalf("expected errMalformedAudioFrame, got %v", err)
		}

		out1, carry1 := alignPCM16(nil, []byte{1})
		if len(out1) != 0 || !bytes.Equal(carry1, []byte{1}) {
			t.Fatalf("chunk1 got out=%v carry=%v", out1, carry1)
		}
		out2, carry2 := alignPCM16(carry1, []byte{2, 3, 4})
		if !bytes.Equal(out2, []byte{1, 2, 3, 4}) || len(carry2) != 0 {
			t.Fatalf("chunk2 got out=%v carry=%v", out2, carry2)
		}
		out3, carry3 := alignPCM16(carry2, []byte{5})
		if len(out3) != 0 || !bytes.Equal(carry3, []byte{5}) {
			t.Fatalf("chunk3 got out=%v carry=%v", out3, carry3)
		}
	})

	t.Run("resume handle and error sanitization boundaries", func(t *testing.T) {
		if isValidResumeHandle("") || isValidResumeHandle(strings.Repeat("h", maxResumeHandleBytes+1)) {
			t.Fatal("empty or oversized resume handle must be rejected")
		}
		if isValidResumeHandle("bad handle") || isValidResumeHandle("bad\x7f") {
			t.Fatal("space/DEL resume handle must be rejected")
		}
		if !isValidResumeHandle(strings.Repeat("h", maxResumeHandleBytes)) || !isValidResumeHandle("!~") {
			t.Fatal("valid boundary resume handles must be accepted")
		}
		if got := formatGeminiError(&geminiErrorPayload{}); got.Error() != "gemini live error: unknown upstream error" {
			t.Fatalf("empty error payload got %q", got.Error())
		}
		if got := formatGeminiError(&geminiErrorPayload{Code: 400, Status: "INVALID_ARGUMENT"}); got.Error() != "gemini live error (400): INVALID_ARGUMENT" {
			t.Fatalf("status fallback got %q", got.Error())
		}
		for _, needle := range []string{"http://x", "key=abc", "ws://x", "wss://x", "Bearer z", "token=1", "secret", "credential", "authorization", "password", "cookie", "oauth", "x-goog-api-key"} {
			got := sanitizeClientVoiceError(errors.New("gemini live error: leaked " + needle))
			if got != "voice service temporarily unavailable" {
				t.Fatalf("sensitive needle %q was not redacted: %q", needle, got)
			}
		}
		clean := "gemini live error (429): quota exceeded"
		if got := sanitizeClientVoiceError(errors.New(clean)); got != clean {
			t.Fatalf("clean error altered: got %q, want %q", got, clean)
		}
	})
}

func TestVoiceHardenR275SetupHandshakeRetryRotationAndAuthenticateHost(t *testing.T) {
	t.Run("setup rejects too many malformed frames and does not retry API errors", func(t *testing.T) {
		malformedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
			for range maxInvalidSetupFrames {
				_ = c.Write(r.Context(), websocket.MessageBinary, []byte{0x01, 0x02})
			}
		}))
		defer malformedSrv.Close()

		b := newUpstreamBridge(Config{
			APIKey:               "dummy-voice-val-r275",
			Endpoint:             "ws" + strings.TrimPrefix(malformedSrv.URL, "http"),
			MaxReconnectAttempts: 0,
		}, make(chan outFrame, 16), make(chan outFrame, 16), make(chan struct{}))
		defer b.Close()
		if _, err := b.dialAndSetup(t.Context(), "en", "Puck", ""); err == nil || !strings.Contains(err.Error(), "too many") {
			t.Fatalf("expected too many malformed frames error, got %v", err)
		}
		if b.Metrics().MalformedJSONFrames < maxInvalidSetupFrames {
			t.Fatalf("expected malformedJSONFrames >= %d, got %d", maxInvalidSetupFrames, b.Metrics().MalformedJSONFrames)
		}

		var dialCount atomic.Int32
		apiErrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			dialCount.Add(1)
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":400,"message":"invalid request"}}`))
		}))
		defer apiErrSrv.Close()

		b2 := newUpstreamBridge(Config{
			APIKey:               "dummy-voice-val-r275",
			Endpoint:             "ws" + strings.TrimPrefix(apiErrSrv.URL, "http"),
			MaxReconnectAttempts: 3,
			Sleep:                func(context.Context, time.Duration) error { return nil },
		}, make(chan outFrame, 16), make(chan outFrame, 16), make(chan struct{}))
		defer b2.Close()
		if err := b2.Speak(t.Context(), "en", "Puck", "hello", 0, 1); err == nil {
			t.Fatal("expected API error")
		}
		if dialCount.Load() != 1 || b2.Metrics().ReconnectAttempts != 0 {
			t.Fatalf("API error must not retry: dials=%d retries=%d", dialCount.Load(), b2.Metrics().ReconnectAttempts)
		}
	})

	t.Run("bridge rotates upstream conn after maxTurnsPerUpstreamConn turns", func(t *testing.T) {
		var conns atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			conns.Add(1)
			_, _, err = c.Read(r.Context()) // setup
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
				return
			}
			for {
				if _, _, err := c.Read(r.Context()); err != nil {
					return
				}
				_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
			}
		}))
		defer srv.Close()

		ctrlCh := make(chan outFrame, 64)
		audioCh := make(chan outFrame, 64)
		b := newUpstreamBridge(Config{
			APIKey:   "dummy-voice-val-r275",
			Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
		}, ctrlCh, audioCh, make(chan struct{}))
		defer b.Close()

		waitTurnComplete := func() {
			t.Helper()
			deadline := time.After(2 * time.Second)
			for {
				select {
				case f := <-ctrlCh:
					if strings.Contains(string(f.data), "TURN_COMPLETE") {
						return
					}
				case <-deadline:
					t.Fatal("timed out waiting for TURN_COMPLETE")
				}
			}
		}

		for i := range maxTurnsPerUpstreamConn {
			if err := b.Speak(t.Context(), "en", "Puck", "q", i, int64(i+1)); err != nil {
				t.Fatalf("turn %d Speak: %v", i, err)
			}
			waitTurnComplete()
		}
		if got := conns.Load(); got != 1 {
			t.Fatalf("expected 1 reused conn for %d turns, got %d", maxTurnsPerUpstreamConn, got)
		}
		// 7th turn must rotate to a new upstream connection.
		if err := b.Speak(t.Context(), "en", "Puck", "q", 6, 7); err != nil {
			t.Fatalf("rotation Speak: %v", err)
		}
		waitTurnComplete()
		if got := conns.Load(); got != 2 {
			t.Fatalf("expected rotation to conn #2 on turn %d, got %d", maxTurnsPerUpstreamConn+1, got)
		}
	})

	t.Run("HandleWS authenticateHost precedence and origin matrix", func(t *testing.T) {
		signer, err := auth.NewSigner("r275-voice-auth-secret")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hub := game.NewHub(10*time.Minute, time.Minute)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		svc := NewService(Config{APIKey: "dummy-voice-val-r275", AllowedOriginPatterns: []string{"*.example.invalid", "*"}})
		defer svc.Close()

		h := svc.HandleWS(hub, signer)

		// Player cookie returns 403 Forbidden.
		reqP := httptest.NewRequest(http.MethodGet, "/ws/voice?room="+room.Code, nil)
		reqP.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(room.Code, "p1")})
		recP := httptest.NewRecorder()
		h.ServeHTTP(recP, reqP)
		if recP.Code != http.StatusForbidden {
			t.Fatalf("player cookie got %d, want 403", recP.Code)
		}

		// No auth returns 401 Unauthorized.
		reqNone := httptest.NewRequest(http.MethodGet, "/ws/voice?room="+room.Code, nil)
		recNone := httptest.NewRecorder()
		h.ServeHTTP(recNone, reqNone)
		if recNone.Code != http.StatusUnauthorized {
			t.Fatalf("no auth got %d, want 401", recNone.Code)
		}

		// Host cookie takes precedence over player query token.
		reqBoth := httptest.NewRequest(http.MethodGet, "/ws/voice?room="+room.Code+"&token="+signer.SignPlayer(room.Code, "p1"), nil)
		reqBoth.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: signer.SignHost(room.Code)})
		if role, _, ok := authenticateHost(reqBoth, signer, room.Code); !ok || role != auth.RoleHost {
			t.Fatalf("expected host cookie precedence, got role=%q ok=%v", role, ok)
		}

		// Origin validation edge cases.
		badOrigins := []string{
			"https://app.example.invalid:",
			"https://app.example.invalid:0443",
			"https://app.example.invalid:0",
			"https://app.example.invalid:65536",
			"https://app.example.invalid/path",
			"https://app.example.invalid?",
			"https://app.example.invalid#frag",
			"https://app\u200b.example.invalid",
			"https://evil.other.invalid",
		}
		for _, origin := range badOrigins {
			r := httptest.NewRequest(http.MethodGet, "https://quiz.example.invalid/ws/voice", nil)
			r.Host = "quiz.example.invalid"
			r.Header.Set("Origin", origin)
			if isAllowedWSOrigin(r, []string{"*.example.invalid", "*"}) {
				t.Fatalf("expected origin %q rejected", origin)
			}
		}
		// Duplicate Origin headers rejected.
		rDup := httptest.NewRequest(http.MethodGet, "https://quiz.example.invalid/ws/voice", nil)
		rDup.Host = "quiz.example.invalid"
		rDup.Header.Add("Origin", "https://quiz.example.invalid")
		rDup.Header.Add("Origin", "https://quiz.example.invalid")
		if isAllowedWSOrigin(rDup, nil) {
			t.Fatal("duplicate Origin headers must be rejected")
		}
		// Wildcard "*" ignored.
		rWild := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/ws/voice", nil)
		rWild.Host = "quiz.example.invalid"
		rWild.Header.Set("Origin", "http://other.domain.invalid")
		if isAllowedWSOrigin(rWild, []string{"*"}) {
			t.Fatal("wildcard * pattern must be ignored")
		}
		// Glob match allowed on matching scheme.
		rGlob := httptest.NewRequest(http.MethodGet, "https://quiz.example.invalid/ws/voice", nil)
		rGlob.Host = "quiz.example.invalid"
		rGlob.RemoteAddr = "127.0.0.1:8080"
		rGlob.Header.Set("X-Forwarded-Proto", "https")
		rGlob.Header.Set("Origin", "https://sub.example.invalid")
		if !isAllowedWSOrigin(rGlob, []string{"*.example.invalid"}) {
			t.Fatal("expected valid glob match allowed")
		}
	})
}

func TestVoiceHardenR275ConcurrentSpeakStopControlAndServiceCloseRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
			return
		}
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"interrupted":true,"turnComplete":true}}`))
		}
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 64)
	writerDone := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-writerDone:
				return
			case <-ctrlCh:
			case <-audioCh:
			}
		}
	}()

	b := newUpstreamBridge(Config{
		APIKey:   "dummy-voice-val-r275",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
	}, ctrlCh, audioCh, writerDone)
	svc := NewService(Config{APIKey: "dummy-voice-val-r275", MaxConnsPerRoom: 4, MaxGlobalConns: 16})

	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				switch (id + i) % 4 {
				case 0:
					_ = b.Speak(t.Context(), "en", "Puck", "hello", i, int64(i+1))
				case 1:
					b.Stop()
				case 2:
					b.sendBinaryForEpoch([]byte{1, 2, 3, 4}, b.Metrics().Epoch)
					_ = b.sendControlFrameForEpochCtx(t.Context(), outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"PING"}`)}, b.Metrics().Epoch)
				case 3:
					_ = svc.allowTurn("R275")
					if err := svc.acquireSessionSlot("R275"); err == nil {
						svc.releaseSlot("R275")
						svc.wg.Done()
					}
					_ = b.Transitions()
				}
			}
		}(w)
	}
	wg.Wait()
	b.Close()
	svc.Close()
	close(writerDone)
	<-drainDone
}
