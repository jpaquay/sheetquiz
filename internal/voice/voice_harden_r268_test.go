package voice

import (
	"context"
	"crypto/tls"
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
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceHardenR268WSOriginPortsControlsAndDowngrade(t *testing.T) {
	t.Parallel()

	rejected := []string{
		"https://quiz.example.test:",
		"https://quiz.example.test:0",
		"https://quiz.example.test:0443",
		"https://quiz.example.test:65536",
		"https://[2001:db8::1]:00080",
		"https://quiz\u202e.example.test",
		"https://quiz\u200b.example.test",
		"https://quiz\u0085.example.test",
		"https://quiz\xff.example.test",
		"https://quiz\u2028.example.test",
		"https://quiz\u2029.example.test",
	}
	for _, origin := range rejected {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
		req.Host = "quiz.example.test"
		req.Header.Set("Origin", origin)
		if isAllowedWSOrigin(req, []string{"quiz.example.test", "[2001:db8::1]:80"}) {
			t.Errorf("expected malformed/control Origin %q rejected", origin)
		}
	}

	// Valid IPv6 and explicit port origins match case-insensitively when scheme is not downgraded.
	reqIPv6 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
	reqIPv6.TLS = &tls.ConnectionState{}
	reqIPv6.Host = "quiz.example.test"
	reqIPv6.Header.Set("Origin", "HTTPS://[2001:DB8::A:1]:8443")
	if !isAllowedWSOrigin(reqIPv6, []string{"[2001:db8::a:1]:8443"}) {
		t.Fatal("valid uppercase IPv6 HTTPS origin should match pattern")
	}

	// Untrusted proxy X-Forwarded-Proto: https must NOT break plain HTTP? Verify auth.IsHTTPS contract:
	// when RemoteAddr is untrusted, X-Forwarded-Proto is ignored so plain http origin matches same host.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice", nil)
	reqUntrusted.RemoteAddr = "198.51.100.77:5555"
	reqUntrusted.Host = "quiz.example.test"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("Origin", "http://quiz.example.test")
	if !isAllowedWSOrigin(reqUntrusted, nil) {
		t.Fatal("untrusted X-Forwarded-Proto should be ignored for HTTP same-host origin")
	}

	// Trusted IPv6 loopback proxy advertising https enforces HTTPS origin (blocks http downgrade).
	reqTrustedV6 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice", nil)
	reqTrustedV6.RemoteAddr = "[::1]:443"
	reqTrustedV6.Host = "quiz.example.test"
	reqTrustedV6.Header.Set("X-Forwarded-Proto", "HTTPS")
	reqTrustedV6.Header.Set("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(reqTrustedV6, []string{"quiz.example.test"}) {
		t.Fatal("trusted IPv6 loopback HTTPS must reject http origin downgrade")
	}

	// Wildcard "*" in AllowedOriginPatterns must never allow arbitrary cross-origin requests.
	reqWild := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
	reqWild.Host = "quiz.example.test"
	reqWild.Header.Set("Origin", "https://attacker.example.test")
	if isAllowedWSOrigin(reqWild, []string{"*", "  *  "}) {
		t.Fatal("wildcard AllowedOriginPatterns must not permit cross-origin")
	}
}

func TestVoiceHardenR268ErrorSanitizationUnicodeControlsAndSecrets(t *testing.T) {
	t.Parallel()

	// New sensitive substrings and Unicode control/format/separator/invalid-UTF8 sequences must be redacted.
	redacted := []error{
		errors.New("gemini live error (401): password mismatch"),
		errors.New("gemini live error (401): cookie expired"),
		errors.New("gemini live error (401): oauth refresh failed"),
		errors.New("gemini live error (403): missing x-goog-user-project header"),
		errors.New("gemini live error (400): bad\u0085nel"),
		errors.New("gemini live error (400): bad\u200bzwsp"),
		errors.New("gemini live error (400): bad\u202ebidi"),
		errors.New("gemini live error (400): bad\ufeffbom"),
		errors.New("gemini live error (400): bad\u2028line"),
		errors.New("gemini live error (400): bad\u2029para"),
		errors.New("gemini live error (400): bad\xffutf8"),
	}
	for _, err := range redacted {
		if got := sanitizeClientVoiceError(err); got != "voice service temporarily unavailable" {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want redacted", err.Error(), got)
		}
	}

	// formatGeminiError strips C1 controls, format chars, and line/paragraph separators.
	formatted := formatGeminiError(&geminiErrorPayload{
		Code:    429,
		Message: "\u0085rate\u200b \u202elimit\u2028\u2029\ufeff!",
	})
	if formatted.Error() != "gemini live error (429): rate limit!" {
		t.Fatalf("formatGeminiError = %q, want %q", formatted.Error(), "gemini live error (429): rate limit!")
	}
	if got := sanitizeClientVoiceError(formatted); got != "gemini live error (429): rate limit!" {
		t.Fatalf("sanitized formatted error = %q", got)
	}

	// If Message contains only unsafe Unicode controls/format chars, fall back to Status.
	fallback := formatGeminiError(&geminiErrorPayload{
		Code:    503,
		Message: "\u0085\u200b\u202e\ufeff",
		Status:  "UNAVAILABLE\u2028",
	})
	if fallback.Error() != "gemini live error (503): UNAVAILABLE" {
		t.Fatalf("formatGeminiError status fallback = %q", fallback.Error())
	}

	// Preserved safe errors remain intact.
	for _, safe := range []string{
		"gemini live error (429): RESOURCE_EXHAUSTED",
		"gemini live error (400): invalid prompt",
	} {
		if got := sanitizeClientVoiceError(errors.New(safe)); got != safe {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want preserved", safe, got)
		}
	}
}

func TestVoiceHardenR268UpstreamSanitizationAndConcurrentCloseRace(t *testing.T) {
	t.Parallel()

	// Upstream WS emits error payloads with oauth / cookie / bidi controls; all sensitive ones redact.
	streamDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":401,"message":"oauth token rejected"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":403,"message":"x-goog-user-project missing"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":429,"message":"quota\u202e exhausted"}}`))
		<-streamDone
	}))
	defer upstream.Close()

	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	ctrlCh := make(chan outFrame, 12)
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{IdleUpstreamTimeout: 2 * time.Second}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.conn = conn
	b.epoch = 1
	b.turnActive = true
	b.transitionLocked(StateSpeaking)
	b.mu.Unlock()

	b.wg.Add(1)
	go b.readUpstreamLoop(conn, 1)

	var errs []string
	deadline := time.After(2 * time.Second)
	for len(errs) < 3 {
		select {
		case f := <-ctrlCh:
			var m map[string]string
			if json.Unmarshal(f.data, &m) == nil && m["type"] == "ERROR" {
				errs = append(errs, m["error"])
			}
		case <-deadline:
			close(streamDone)
			t.Fatalf("timed out waiting for ERROR frames, got %v", errs)
		}
	}
	close(streamDone)
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	b.wg.Wait()

	if errs[0] != "voice service temporarily unavailable" || errs[1] != "voice service temporarily unavailable" {
		t.Fatalf("sensitive upstream errors leaked: %v", errs[:2])
	}
	if errs[2] != "gemini live error (429): quota exhausted" {
		t.Fatalf("bidi control not stripped from safe upstream error: %q", errs[2])
	}

	// Concurrent HandleWS origin rejection + error sanitization + Close under -race.
	signer, err := auth.NewSigner("dummy-r268-voice-signing-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	svc := NewService(Config{
		APIKey:                "dummy-r268-api-value",
		AllowedOriginPatterns: []string{"*", "quiz.example.test"},
		MaxConnsPerRoom:       4,
		MaxGlobalConns:        8,
	})
	handler := svc.HandleWS(hub, signer)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice?room="+room.Code+"&token="+hostTok, nil)
				req.TLS = &tls.ConnectionState{}
				req.Host = "quiz.example.test"
				if i%2 == 0 {
					req.Header.Set("Origin", "http://quiz.example.test") // downgrade
				} else {
					req.Header.Set("Origin", "https://quiz.example.test:0443") // malformed port
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Errorf("expected 403, got %d", rec.Code)
				}
				_ = sanitizeClientVoiceError(fmt.Errorf("gemini live error: cookie=c-%d-%d", id, i))
				_ = sanitizeControlText("ok\u202e\u200btext", 16)
			}
		}(g)
	}
	svc.Close()
	wg.Wait()
}
