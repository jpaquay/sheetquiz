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

func TestVoiceHardenR263WSOriginEdgeCasesAndTLSDowngrade(t *testing.T) {
	t.Parallel()

	// Reject bare trailing query/fragment markers, backslashes, userinfo, and port mismatches.
	rejected := []string{
		"https://quiz.example.test?",
		"https://quiz.example.test#",
		"https://quiz.example.test\\",
		"https://quiz.example.test/path",
		"https://quiz.example.test?a=1",
		"https://quiz.example.test#frag",
		"https://user@quiz.example.test",
		"https://quiz.example.test:443", // port mismatch against r.Host "quiz.example.test"
		"null",
		"wss://quiz.example.test",
	}
	for _, origin := range rejected {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
		req.Host = "quiz.example.test"
		req.Header.Set("Origin", origin)
		if isAllowedWSOrigin(req, []string{"quiz.example.test"}) {
			t.Errorf("expected Origin %q rejected", origin)
		}
	}

	// Direct TLS connection ignores X-Forwarded-Proto: http downgrade spoof.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.RemoteAddr = "127.0.0.1:443"
	tlsReq.Host = "quiz.example.test"
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	tlsReq.Header.Set("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(tlsReq, []string{"quiz.example.test"}) {
		t.Fatal("HTTP origin on TLS connection must fail closed despite X-Forwarded-Proto: http")
	}
	tlsReq.Header.Set("Origin", "https://QUIZ.EXAMPLE.TEST")
	if !isAllowedWSOrigin(tlsReq, nil) {
		t.Fatal("mixed-case HTTPS same-host origin on TLS connection should be allowed")
	}

	// Trusted proxy with "https, http" enforces HTTPS; "http, https" does not.
	proxyHTTPS := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice", nil)
	proxyHTTPS.RemoteAddr = "127.0.0.1:8080"
	proxyHTTPS.Host = "quiz.example.test"
	proxyHTTPS.Header.Set("X-Forwarded-Proto", "https, http")
	proxyHTTPS.Header.Set("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(proxyHTTPS, nil) {
		t.Fatal("HTTP origin must be rejected when first trusted X-Forwarded-Proto is https")
	}
	proxyHTTP := proxyHTTPS.Clone(proxyHTTPS.Context())
	proxyHTTP.Header.Set("X-Forwarded-Proto", "http, https")
	if !isAllowedWSOrigin(proxyHTTP, nil) {
		t.Fatal("HTTP origin should be allowed when first trusted X-Forwarded-Proto is http")
	}
}

func TestVoiceHardenR263ErrorSanitizationAndUpstreamInStreamRedaction(t *testing.T) {
	t.Parallel()

	// Redact wrapped errors, sensitive keywords, and control chars.
	redacted := []error{
		fmt.Errorf("wrapped: %w", errors.New("gemini live error (400): bad request")),
		errors.New("gemini live error (401): bearer dummy-tok-value"),
		errors.New("gemini live error (403): invalid token provided"),
		errors.New("gemini live error (403): secret mismatch"),
		errors.New("gemini live error (403): credential expired"),
		errors.New("gemini live error (401): authorization required"),
		errors.New("gemini live error: dial ws://internal.example.test"),
		errors.New("gemini live error: dial wss://internal.example.test"),
		errors.New("gemini live error: bad\nline"),
		errors.New("gemini live error: bad\x00byte"),
		errors.New("gemini live error: bad\x7fdel"),
	}
	for _, err := range redacted {
		if got := sanitizeClientVoiceError(err); got != "voice service temporarily unavailable" {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want redacted", err, got)
		}
	}

	// Safe prefix-matched Gemini errors remain visible.
	safe := []error{
		errors.New("gemini live error (400): bad request"),
		errors.New("gemini live error (429): RESOURCE_EXHAUSTED"),
	}
	for _, err := range safe {
		if got := sanitizeClientVoiceError(err); got != err.Error() {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want %q", err, got, err.Error())
		}
	}

	// In-stream msg.Error in readUpstreamLoop must be sanitized before sending ERROR frame to client.
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":403,"message":"bearer dummy-upstream-tok rejected"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":429,"message":"quota exceeded"}}`))
		<-done
	}))
	defer srv.Close()

	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	ctrlCh := make(chan outFrame, 8)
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

	var msgs []string
	deadline := time.After(2 * time.Second)
	for len(msgs) < 2 {
		select {
		case f := <-ctrlCh:
			var payload map[string]string
			if json.Unmarshal(f.data, &payload) == nil && payload["type"] == "ERROR" {
				msgs = append(msgs, payload["error"])
			}
		case <-deadline:
			close(done)
			t.Fatalf("timed out waiting for ERROR frames, got %v", msgs)
		}
	}
	close(done)
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	b.wg.Wait()

	if msgs[0] != "voice service temporarily unavailable" {
		t.Fatalf("sensitive in-stream error leaked to client: %q", msgs[0])
	}
	if msgs[1] != "gemini live error (429): quota exceeded" {
		t.Fatalf("safe in-stream error altered: %q", msgs[1])
	}
}

func TestVoiceHardenR263HandleWSCloseOnRoomCloseAndServiceShutdownRace(t *testing.T) {
	signer, err := auth.NewSigner("dummy-r263-voice-signing-material")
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
		APIKey:             "dummy-r263-voice-value",
		ClientPingInterval: time.Hour,
		ClientPingTimeout:  time.Second,
		MaxConnsPerRoom:    4,
		MaxGlobalConns:     8,
	})
	defer svc.Close()

	mux := http.NewServeMux()
	mux.Handle("GET /ws/voice", svc.HandleWS(hub, signer))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Closing an active room tears down the connected voice WS cleanly.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/voice?room=" + room.Code + "&token=" + hostTok
	conn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	// Read initial STATUS ready frame.
	if _, _, err := conn.Read(context.Background()); err != nil {
		t.Fatalf("read ready frame: %v", err)
	}

	room.Stop()
	readCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatal("expected WS closed after room.Stop()")
	}
	_ = conn.CloseNow()

	// Subsequent upgrade against closed room returns 410 Gone.
	recGone := httptest.NewRecorder()
	reqGone := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice?room="+room.Code+"&token="+hostTok, nil)
	reqGone.Host = "quiz.example.test"
	svc.HandleWS(hub, signer)(recGone, reqGone)
	if recGone.Code != http.StatusGone {
		t.Fatalf("HandleWS on closed room status = %d, want 410", recGone.Code)
	}

	// Origin rejection returns 403 Forbidden with bare trailing '?'.
	recOrig := httptest.NewRecorder()
	reqOrig := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice?room="+room.Code+"&token="+hostTok, nil)
	reqOrig.Host = "quiz.example.test"
	reqOrig.Header.Set("Origin", "https://quiz.example.test?")
	svc.HandleWS(hub, signer)(recOrig, reqOrig)
	if recOrig.Code != http.StatusForbidden {
		t.Fatalf("HandleWS with bad origin status = %d, want 403", recOrig.Code)
	}

	// Concurrent origin/error-sanitization/Close stress under -race.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws/voice", nil)
				req.TLS = &tls.ConnectionState{}
				req.Host = "quiz.example.test"
				req.Header.Set("Origin", "https://quiz.example.test?")
				_ = isAllowedWSOrigin(req, []string{"quiz.example.test"})
				_ = sanitizeClientVoiceError(fmt.Errorf("gemini live error: bearer tok-%d-%d", id, i))
			}
		}(g)
	}
	svc.Close()
	wg.Wait()
}
