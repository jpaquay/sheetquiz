package voice

import (
	"context"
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

func TestVoiceHardenR257SanitizeClientVoiceErrorCaseInsensitive(t *testing.T) {
	redacted := []error{
		errors.New("gemini live error (400): API_KEY_INVALID"),
		errors.New("gemini live error: invalid KEY supplied"),
		errors.New("gemini live error: dial HTTP://internal.example.test"),
		errors.New("gemini live error: HTTPS://upstream.example.test/debug"),
		errors.New("gemini live error: mixed HtTp endpoint"),
	}
	for _, err := range redacted {
		if got := sanitizeClientVoiceError(err); got != "voice service temporarily unavailable" {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want redacted", err, got)
		}
	}

	preserved := []error{
		errors.New("gemini live error (429): RESOURCE_EXHAUSTED"),
		errors.New("gemini live error (400): invalid prompt"),
	}
	for _, err := range preserved {
		if got := sanitizeClientVoiceError(err); got != err.Error() {
			t.Errorf("sanitizeClientVoiceError(%q) = %q, want %q", err, got, err.Error())
		}
	}
}

func TestVoiceHardenR257AllowTurnClockSkewAndRoomCapBoundaries(t *testing.T) {
	// Negative MaxReconnectAttempts stays negative (disables retries); > max is clamped.
	negSvc := NewService(Config{MaxReconnectAttempts: -1})
	defer negSvc.Close()
	if negSvc.cfg.MaxReconnectAttempts != -1 {
		t.Fatalf("negative MaxReconnectAttempts = %d, want -1", negSvc.cfg.MaxReconnectAttempts)
	}
	highSvc := NewService(Config{MaxReconnectAttempts: MaxAllowedReconnectAttempts + 50})
	defer highSvc.Close()
	if highSvc.cfg.MaxReconnectAttempts != MaxAllowedReconnectAttempts {
		t.Fatalf("high MaxReconnectAttempts = %d, want %d", highSvc.cfg.MaxReconnectAttempts, MaxAllowedReconnectAttempts)
	}

	// nil service and zero TurnInterval/TurnBurst fail closed.
	var nilSvc *Service
	if nilSvc.allowTurn("R1") {
		t.Fatal("nil service allowTurn must return false")
	}
	badRec := httptest.NewRecorder()
	nilSvc.HandleStatus(badRec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if badRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil HandleStatus = %d, want 503", badRec.Code)
	}

	// HandleStatus returns expected JSON metadata without exposing APIKey.
	const dummyToken = "r257-dummy-credential-never-exposed"
	statusSvc := NewService(Config{APIKey: dummyToken, Model: "gemini-test", Voice: "Aoede"})
	defer statusSvc.Close()
	okRec := httptest.NewRecorder()
	statusSvc.HandleStatus(okRec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if okRec.Code != http.StatusOK || strings.Contains(okRec.Body.String(), dummyToken) {
		t.Fatalf("HandleStatus code=%d body=%q", okRec.Code, okRec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(okRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal status JSON: %v", err)
	}
	if payload["gemini_live_enabled"] != true || payload["default_voice"] != "Aoede" {
		t.Fatalf("unexpected status payload: %v", payload)
	}

	// Backward clock skew must not refill tokens or regress lastSeen.
	var clockMu sync.Mutex
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc := NewService(Config{
		TurnBurst:    2,
		TurnInterval: 10 * time.Second,
		Clock: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})
	defer svc.Close()

	if !svc.allowTurn("ROOM1") || !svc.allowTurn("ROOM1") {
		t.Fatal("first two burst turns should be allowed")
	}
	if svc.allowTurn("ROOM1") {
		t.Fatal("third turn without elapsed time should be rejected")
	}
	clockMu.Lock()
	now = now.Add(-30 * time.Second)
	clockMu.Unlock()
	if svc.allowTurn("ROOM1") {
		t.Fatal("backward clock skew must not refill turn bucket")
	}

	// Seed 512 buckets at exact cutoff (now - 15m, NOT strictly Before cutoff).
	// Calling allowTurn for existing ROOM1 must keep map bounded at 512 and retain ROOM1.
	clockMu.Lock()
	now = time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	exactCutoff := now.Add(-15 * time.Minute)
	clockMu.Unlock()

	svc.roomMu.Lock()
	svc.roomTurns = make(map[string]*turnBucket, 512)
	svc.roomTurns["ROOM1"] = &turnBucket{tokens: 2, lastSeen: now}
	for i := 1; i < 512; i++ {
		svc.roomTurns[fmt.Sprintf("OLD%d", i)] = &turnBucket{tokens: 1, lastSeen: exactCutoff}
	}
	svc.roomMu.Unlock()

	if !svc.allowTurn("ROOM1") {
		t.Fatal("existing ROOM1 with fresh tokens should pass")
	}
	svc.roomMu.Lock()
	size := len(svc.roomTurns)
	_, hasRoom1 := svc.roomTurns["ROOM1"]
	svc.roomMu.Unlock()
	if size != 511 || !hasRoom1 {
		t.Fatalf("after exact-cutoff eviction: size=%d hasRoom1=%v, want 511 and true", size, hasRoom1)
	}
}

func TestVoiceHardenR257SetupHandshakeExactlySevenInvalidAndErrorClearsResume(t *testing.T) {
	// 1. Server sends maxInvalidSetupFrames-1 (7) invalid frames, then benign {}, then setupComplete -> succeeds.
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		for i := range maxInvalidSetupFrames - 1 {
			if i%2 == 0 {
				_ = conn.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02})
			} else {
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{bad`))
			}
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		time.Sleep(50 * time.Millisecond)
	}))
	defer okServer.Close()

	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{
		APIKey:   "r257-dummy",
		Endpoint: "ws" + strings.TrimPrefix(okServer.URL, "http"),
		Model:    "models/" + DefaultModel,
		Voice:    DefaultVoice,
	}, ctrlCh, audioCh, writerDone)
	if err := b.Speak(context.Background(), "en", DefaultVoice, "Hello", 0, 1); err != nil {
		t.Fatalf("Speak should succeed with %d invalid setup frames, got %v", maxInvalidSetupFrames-1, err)
	}
	if got := b.Metrics().MalformedJSONFrames; got != maxInvalidSetupFrames-1 {
		t.Fatalf("MalformedJSONFrames = %d, want %d", got, maxInvalidSetupFrames-1)
	}
	b.Close()
	close(writerDone)

	// 2. Server returns non-retryable Gemini error during setup while resuming -> no retry, clears resumeHandle, redacted.
	errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":403,"message":"API_KEY_INVALID"}}`))
		time.Sleep(50 * time.Millisecond)
	}))
	defer errServer.Close()

	ctrlCh2 := make(chan outFrame, 16)
	audioCh2 := make(chan outFrame, 16)
	writerDone2 := make(chan struct{})
	b2 := newUpstreamBridge(Config{
		APIKey:               "r257-dummy",
		Endpoint:             "ws" + strings.TrimPrefix(errServer.URL, "http"),
		Model:                DefaultModel,
		Voice:                DefaultVoice,
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: time.Millisecond,
	}, ctrlCh2, audioCh2, writerDone2)
	b2.mu.Lock()
	b2.resumeHandle = "stale-resume-r257"
	b2.mu.Unlock()

	err := b2.Speak(context.Background(), "en", DefaultVoice, "Hello", 0, 2)
	if !isNonRetryableGeminiError(err) {
		t.Fatalf("expected non-retryable geminiAPIError, got %v", err)
	}
	if b2.Metrics().ReconnectAttempts != 0 {
		t.Fatalf("ReconnectAttempts = %d, want 0 for non-retryable setup error", b2.Metrics().ReconnectAttempts)
	}
	b2.mu.Lock()
	remHandle := b2.resumeHandle
	b2.mu.Unlock()
	if remHandle != "" {
		t.Fatalf("resumeHandle = %q, want cleared after setup error", remHandle)
	}
	if got := sanitizeClientVoiceError(err); got != "voice service temporarily unavailable" {
		t.Fatalf("setup error leaked upstream detail: %q", got)
	}
	b2.Close()
	close(writerDone2)
}

func TestVoiceHardenR257AuthHostPrecedenceAndConcurrentStatusTurnRace(t *testing.T) {
	signer, err := auth.NewSigner("dummy-token-r257-signing-material")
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
	playerTok := signer.SignPlayerWithTTL(room.Code, "player-1", 30*time.Minute)

	// Valid host cookie wins over invalid query token.
	r1 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice?room="+room.Code+"&token=bad", nil)
	r1.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if role, _, ok := authenticateHost(r1, signer, room.Code); !ok || role != auth.RoleHost {
		t.Fatalf("valid host cookie precedence failed: role=%q ok=%v", role, ok)
	}

	// Valid host query token wins over player cookie.
	r2 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice?room="+room.Code+"&token="+hostTok, nil)
	r2.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if role, _, ok := authenticateHost(r2, signer, room.Code); !ok || role != auth.RoleHost {
		t.Fatalf("host query token precedence failed: role=%q ok=%v", role, ok)
	}

	// Invalid host cookie + valid player query token yields RolePlayer -> HandleWS returns 403.
	svc := NewService(Config{APIKey: "r257-dummy-key", MaxConnsPerRoom: 3, MaxGlobalConns: 6, TurnBurst: 4, TurnInterval: 5 * time.Millisecond})
	defer svc.Close()
	r3 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws/voice?room="+room.Code+"&token="+playerTok, nil)
	r3.Host = "quiz.example.test"
	r3.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: "invalid"})
	rec3 := httptest.NewRecorder()
	svc.HandleWS(hub, signer)(rec3, r3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("HandleWS with invalid host cookie + player token = %d, want 403", rec3.Code)
	}

	// Unmarshalable JSON and pre-canceled ctx return false cleanly without panicking.
	ctrlCh := make(chan outFrame, 2)
	audioCh := make(chan outFrame, 2)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	if b.sendControlJSONForEpochCtx(context.Background(), make(chan int), 0) {
		t.Fatal("unmarshalable JSON should return false")
	}
	b.sendJSONForEpoch(make(chan int), 0)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if b.sendControlJSONForEpochCtx(canceled, map[string]string{"type": "PING"}, 0) {
		t.Fatal("canceled ctx should return false")
	}

	// Concurrent HandleStatus, allowTurn, acquire/release, sanitizeClientVoiceError, and bridge sends.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				svc.HandleStatus(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
				roomID := fmt.Sprintf("R257-%d", (id+i)%4)
				_ = svc.allowTurn(roomID)
				if err := svc.acquireSlot(roomID); err == nil {
					svc.releaseSlot(roomID)
				}
				if err := svc.acquireSessionSlot(roomID); err == nil {
					svc.releaseSlot(roomID)
					svc.wg.Done()
				}
				_ = sanitizeClientVoiceError(errors.New("gemini live error (400): API_KEY_INVALID"))
				_ = b.sendControlJSONForEpochCtx(canceled, map[string]string{"type": "STATUS"}, 0)
				_ = b.Metrics()
			}
		}(g)
	}
	wg.Wait()
	b.Close()
	close(writerDone)
}
