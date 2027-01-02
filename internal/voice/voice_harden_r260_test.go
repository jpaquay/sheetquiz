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
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
)

func TestVoiceHardenR260OriginAndAuthHostBounds(t *testing.T) {
	t.Parallel()

	if isAllowedWSOrigin(nil, []string{"quiz.example.test"}) {
		t.Fatal("nil request must fail closed")
	}

	reqDup := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice", nil)
	reqDup.Host = "quiz.example.test"
	reqDup.Header.Add("Origin", "http://quiz.example.test")
	reqDup.Header.Add("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(reqDup, []string{"quiz.example.test"}) {
		t.Fatal("duplicate Origin headers must fail closed")
	}

	reqHTTPS := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice", nil)
	reqHTTPS.Host = "quiz.example.test"
	reqHTTPS.RemoteAddr = "100.64.0.10:443"
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	reqHTTPS.Header.Set("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(reqHTTPS, []string{"quiz.example.test"}) {
		t.Fatal("http origin downgrade on trusted https hop must fail closed")
	}

	reqUntrusted := reqHTTPS.Clone(reqHTTPS.Context())
	reqUntrusted.RemoteAddr = "203.0.113.5:443"
	if !isAllowedWSOrigin(reqUntrusted, []string{"quiz.example.test"}) {
		t.Fatal("spoofed X-Forwarded-Proto from untrusted peer should not trigger HTTPS downgrade")
	}

	reqBadPat := httptest.NewRequest(http.MethodGet, "http://other.example.test/ws/voice", nil)
	reqBadPat.Host = "other.example.test"
	reqBadPat.Header.Set("Origin", "http://sub.example.test")
	if isAllowedWSOrigin(reqBadPat, []string{"*", "[unclosed"}) {
		t.Fatal("wildcard and invalid path.Match pattern must fail closed")
	}

	signer, err := auth.NewSigner("r260-voice-auth-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("VROOM1")
	playerTok := signer.SignPlayer("VROOM1", "p1")

	// Host cookie takes precedence over query token and player cookie.
	reqHost := httptest.NewRequest(http.MethodGet, "/ws/voice?room=VROOM1&token="+playerTok, nil)
	reqHost.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	reqHost.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if role, _, ok := authenticateHost(reqHost, signer, "VROOM1"); !ok || role != auth.RoleHost {
		t.Fatalf("expected host cookie precedence, got (%q,%v)", role, ok)
	}

	// Player-only request returns RolePlayer so HandleWS responds 403 rather than 401.
	reqPlayer := httptest.NewRequest(http.MethodGet, "/ws/voice?room=VROOM1", nil)
	reqPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if role, _, ok := authenticateHost(reqPlayer, signer, "VROOM1"); !ok || role != auth.RolePlayer {
		t.Fatalf("expected player role returned for 403 mapping, got (%q,%v)", role, ok)
	}

	// nil request/signer fail closed.
	if _, _, ok := authenticateHost(nil, signer, "VROOM1"); ok {
		t.Fatal("nil request must fail closed")
	}
	if _, _, ok := authenticateHost(reqHost, nil, "VROOM1"); ok {
		t.Fatal("nil signer must fail closed")
	}
}

type r260AsError struct {
	target *geminiAPIError
}

func (e r260AsError) Error() string { return "wrapped-as" }
func (e r260AsError) As(dst any) bool {
	if p, ok := dst.(**geminiAPIError); ok {
		*p = e.target
		return true
	}
	return false
}

type r260MultiError struct {
	errs []error
}

func (e r260MultiError) Error() string   { return "multi" }
func (e r260MultiError) Unwrap() []error { return e.errs }

func TestVoiceHardenR260AudioFramingCarryAndErrorSanitization(t *testing.T) {
	t.Parallel()

	// decodeBoundedPCM16 bounds.
	if _, err := decodeBoundedPCM16("AAAA", 3); !errors.Is(err, errOversizedAudioFrame) {
		t.Fatalf("expected errOversizedAudioFrame, got %v", err)
	}
	if _, err := decodeBoundedPCM16("!!!invalid!!!", 64); !errors.Is(err, errMalformedAudioFrame) {
		t.Fatalf("expected errMalformedAudioFrame, got %v", err)
	}
	gotPCM, err := decodeBoundedPCM16(base64.StdEncoding.EncodeToString([]byte{1, 2, 3, 4}), 0)
	if err != nil || !bytes.Equal(gotPCM, []byte{1, 2, 3, 4}) {
		t.Fatalf("default cap decode failed: %v %v", gotPCM, err)
	}

	// alignPCM16 odd-byte carry across 5 chunks reconstructs exact stream.
	chunks := [][]byte{{0x01}, {0x02, 0x03}, {0x04}, {0x05, 0x06, 0x07}, {0x08}}
	var (
		carry []byte
		out   []byte
	)
	for _, ch := range chunks {
		var aligned []byte
		aligned, carry = alignPCM16(carry, ch)
		if len(aligned)%2 != 0 {
			t.Fatalf("emitted odd-length PCM16 chunk: %d", len(aligned))
		}
		out = append(out, aligned...)
	}
	if len(carry) != 0 || !bytes.Equal(out, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("reconstructed stream mismatch: out=%v carry=%v", out, carry)
	}

	// formatGeminiError fallbacks and control-char stripping.
	if got := formatGeminiError(&geminiErrorPayload{Code: 429, Message: "\x00rate\nlimit\x7f"}).Error(); got != "gemini live error (429): ratelimit" {
		t.Fatalf("unexpected formatted error: %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{Status: "UNAVAILABLE"}).Error(); got != "gemini live error: UNAVAILABLE" {
		t.Fatalf("unexpected status fallback: %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{}).Error(); got != "gemini live error: unknown upstream error" {
		t.Fatalf("unexpected unknown fallback: %q", got)
	}

	// hasNonNilGeminiAPIError depth limit, multi-error, As(), and typed nil.
	var typedNil *geminiAPIError
	if isNonRetryableGeminiError(typedNil) {
		t.Fatal("typed nil *geminiAPIError must not match")
	}
	if !isNonRetryableGeminiError(r260AsError{target: &geminiAPIError{msg: "x"}}) {
		t.Fatal("expected As() match for non-nil *geminiAPIError")
	}
	if isNonRetryableGeminiError(r260AsError{target: nil}) {
		t.Fatal("expected As() false for nil *geminiAPIError")
	}
	if !isNonRetryableGeminiError(r260MultiError{errs: []error{errors.New("a"), &geminiAPIError{msg: "b"}}}) {
		t.Fatal("expected multi-error unwrap match")
	}
	var deep error = &geminiAPIError{msg: "leaf"}
	for i := 0; i <= maxErrorUnwrapDepth; i++ {
		deep = fmt.Errorf("wrap-%d: %w", i, deep)
	}
	if isNonRetryableGeminiError(deep) {
		t.Fatal("expected depth-exceeded unwrap chain to return false")
	}

	// sanitizeClientVoiceError masks sensitive keywords (case-insensitive).
	if got := sanitizeClientVoiceError(errors.New("gemini live error: invalid API KEY")); got != "voice service temporarily unavailable" {
		t.Fatalf("expected key error redacted, got %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error: HTTP 500")); got != "voice service temporarily unavailable" {
		t.Fatalf("expected HTTP error redacted, got %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error (400): bad request")); got != "gemini live error (400): bad request" {
		t.Fatalf("expected safe gemini live error preserved, got %q", got)
	}
}

func TestVoiceHardenR260StateMachineAndBridgeReadLoopRace(t *testing.T) {
	t.Parallel()

	// Exhaustive StateClosed terminal check.
	allStates := []BridgeState{StateIdle, StateSpeaking, StateInterrupted, StateResuming, StateReconnecting, StateError, StateClosed, BridgeState("unknown")}
	for _, next := range allStates {
		if isValidTransition(StateClosed, next) {
			t.Fatalf("StateClosed must never transition to %q", next)
		}
	}
	for _, s := range allStates[:len(allStates)-2] {
		if !isValidTransition(s, s) {
			t.Fatalf("expected self-transition allowed for %q", s)
		}
	}

	// Drive readUpstreamLoop via loopback WebSocket server.
	ready := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()

		// 1. Binary (non-text) frame -> malformedJSONFrames++
		_ = conn.Write(ctx, websocket.MessageBinary, []byte{0xde, 0xad})
		// 2. SessionResumptionUpdate valid & invalid
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"handle-r260-ok"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"bad handle"}}`))
		// 3. Oversized audio frame -> droppedAudioFrames++, oversizedAudioFrames++
		oversized := strings.Repeat("A", DefaultMaxAudioBase64Len+4)
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"`+oversized+`"}}]}}}`))
		// 4. Malformed audio frame -> droppedAudioFrames++, malformedAudioFrames++
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"***bad***"}}]}}}`))
		// 5. Odd byte PCM followed by completing byte PCM
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"`+base64.StdEncoding.EncodeToString([]byte{0x11})+`"}}]}}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"mimeType":"audio/pcm","data":"`+base64.StdEncoding.EncodeToString([]byte{0x22})+`"}}]}}}`))
		// 6. GoAway -> StateReconnecting
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"goAway":{"timeLeft":"10s"}}`))
		// 7. Interrupted + TurnComplete in single frame
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"interrupted":true,"turnComplete":true}}`))
		<-ready
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	conn.SetReadLimit(DefaultUpstreamWSReadLimit)
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	cfg := Config{
		IdleUpstreamTimeout: 2 * time.Second,
	}
	b := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.conn = conn
	b.epoch = 1
	b.turnActive = true
	b.transitionLocked(StateSpeaking)
	b.mu.Unlock()

	b.wg.Add(1)
	go b.readUpstreamLoop(conn, 1)

	// Drain control frames until we see both INTERRUPTED and TURN_COMPLETE.
	var sawInterrupted, sawTurnComplete, sawGoAway bool
	deadline := time.After(3 * time.Second)
	for !(sawInterrupted && sawTurnComplete && sawGoAway) {
		select {
		case f := <-ctrlCh:
			var m map[string]any
			if json.Unmarshal(f.data, &m) == nil {
				switch m["type"] {
				case "INTERRUPTED":
					sawInterrupted = true
				case "TURN_COMPLETE":
					sawTurnComplete = true
				case "STATUS":
					if m["state"] == "reconnecting" && m["detail"] == "10s" {
						sawGoAway = true
					}
				}
			}
		case <-deadline:
			close(ready)
			t.Fatalf("timed out waiting for control frames: interrupted=%v turnComplete=%v goAway=%v", sawInterrupted, sawTurnComplete, sawGoAway)
		}
	}
	close(ready)
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	b.wg.Wait()

	metrics := b.Metrics()
	if metrics.MalformedJSONFrames < 1 {
		t.Fatalf("expected MalformedJSONFrames>=1, got %d", metrics.MalformedJSONFrames)
	}
	if metrics.OversizedAudioFrames != 1 || metrics.MalformedAudioFrames != 1 || metrics.DroppedAudioFrames != 2 {
		t.Fatalf("unexpected audio counters: %+v", metrics)
	}
	if metrics.InterruptCount != 1 {
		t.Fatalf("expected InterruptCount=1, got %d", metrics.InterruptCount)
	}
	b.mu.Lock()
	handle := b.resumeHandle
	b.mu.Unlock()
	if handle != "handle-r260-ok" {
		t.Fatalf("resumeHandle=%q, want handle-r260-ok", handle)
	}

	// Verify aligned 2-byte PCM frame was emitted (or drained on interrupt).
	select {
	case af := <-audioCh:
		if len(af.data) != 2 || !bytes.Equal(af.data, []byte{0x11, 0x22}) {
			t.Fatalf("unexpected aligned audio frame: %v", af.data)
		}
	default:
		if metrics.DrainedAudioFrames == 0 {
			t.Fatal("expected aligned audio frame either delivered or drained on interrupt")
		}
	}

	// Concurrent slot/turn/metrics stress under -race.
	svcCfg := Config{
		APIKey:          "dummy-r260-test-value",
		MaxConnsPerRoom: 2,
		MaxGlobalConns:  4,
	}
	svc := NewService(svcCfg)
	defer svc.Close()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			code := fmt.Sprintf("RM%d", id%3)
			for i := 0; i < 10; i++ {
				if err := svc.acquireSessionSlot(code); err == nil {
					_ = svc.allowTurn(code)
					svc.releaseSlot(code)
					svc.wg.Done()
				}
				_ = b.Metrics()
				_ = b.Transitions()
			}
		}(g)
	}
	wg.Wait()
}
