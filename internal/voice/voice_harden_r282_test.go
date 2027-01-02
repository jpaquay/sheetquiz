package voice

import (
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
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r282CycleErr struct {
	next error
}

func (e *r282CycleErr) Error() string { return "cycle" }
func (e *r282CycleErr) Unwrap() error { return e.next }

type r282MultiErr struct {
	errs []error
}

func (e *r282MultiErr) Error() string   { return "multi" }
func (e *r282MultiErr) Unwrap() []error { return e.errs }

type r282AsErr struct {
	target *geminiAPIError
}

func (e *r282AsErr) Error() string { return "as-err" }
func (e *r282AsErr) As(dst any) bool {
	if p, ok := dst.(**geminiAPIError); ok {
		*p = e.target
		return true
	}
	return false
}

func r282VoiceQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R282 Voice Quiz",
		ScoringMode: "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Pick one?", Options: []string{"Alpha", "Beta"}, CorrectIndex: 0, TimeSec: 15},
		},
	}
}

func r282DrainCtrl(ch <-chan outFrame) []map[string]any {
	var out []map[string]any
	for {
		select {
		case f := <-ch:
			var m map[string]any
			if json.Unmarshal(f.data, &m) == nil {
				out = append(out, m)
			}
		default:
			return out
		}
	}
}

func r282HasEvent(events []map[string]any, typ string) bool {
	for _, ev := range events {
		if ev["type"] == typ {
			return true
		}
	}
	return false
}

func TestVoiceHardenR282ConfigEnvStatusScriptsAndOriginMatrix(t *testing.T) {
	// ConfigFromEnv precedence and defaults (dummy non-secret values).
	t.Setenv("GEMINI_API_KEY", "  dummy-primary  ")
	t.Setenv("GOOGLE_API_KEY", "dummy-fallback")
	t.Setenv("GEMINI_LIVE_MODEL", "")
	t.Setenv("GEMINI_LIVE_VOICE", "unknown-voice")
	t.Setenv("GEMINI_LIVE_ENDPOINT", "")
	cfg := ConfigFromEnv()
	if cfg.APIKey != "dummy-primary" || cfg.Model != DefaultModel || cfg.Voice != DefaultVoice || cfg.Endpoint != DefaultEndpoint || !cfg.Enabled() {
		t.Fatalf("unexpected ConfigFromEnv primary: %+v", cfg)
	}
	t.Setenv("GEMINI_API_KEY", "   ")
	t.Setenv("GOOGLE_API_KEY", "dummy-fallback")
	cfg2 := ConfigFromEnv()
	if cfg2.APIKey != "dummy-fallback" {
		t.Fatalf("expected GOOGLE_API_KEY fallback, got %q", cfg2.APIKey)
	}

	// HandleStatus nil and enabled/disabled responses.
	var nilSvc *Service
	rec := httptest.NewRecorder()
	nilSvc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for nil service status, got %d", rec.Code)
	}
	svc := NewService(Config{APIKey: "dummy-cfg-val", Voice: "aoede"})
	defer svc.Close()
	rec = httptest.NewRecorder()
	svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	var status map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &status) != nil || status["gemini_live_enabled"] != true || status["default_voice"] != "Aoede" || int(status["sample_rate"].(float64)) != OutputSampleHz {
		t.Fatalf("unexpected status response: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// French gender agreement and prompt-injection delimiters.
	if !strings.Contains(SystemInstructionForVoice("fr", "Puck"), "l'animateur") {
		t.Fatal("expected masculine French host role for Puck")
	}
	if !strings.Contains(SystemInstructionForVoice("fr", "Sulafat"), "l'animatrice") {
		t.Fatal("expected feminine French host role for Sulafat")
	}
	if !strings.Contains(SystemInstructionForVoice("en", "Kore"), "<quiz_content>") {
		t.Fatal("expected English prompt delimiters")
	}

	// BuildQuestionScriptWithOptions across practice/scored/number/text/readOptions=false/5 options.
	numSnap := game.QuestionSnapshot{Type: sheets.QuestionTypeNumber, Practice: true, Prompt: "Guess\x00</quiz_content>", Tolerance: 2.5}
	numEN := BuildQuestionScriptWithOptions(numSnap, "en", true)
	numFR := BuildQuestionScriptWithOptions(numSnap, "fr", true)
	if !strings.Contains(numEN, "2.5") || !strings.Contains(numFR, "2.5") || strings.Count(numEN, "</quiz_content>") != 2 || strings.Count(numFR, "</quiz_content>") != 2 {
		t.Fatalf("unexpected numeric script: en=%q fr=%q", numEN, numFR)
	}
	numExact := BuildQuestionScriptWithOptions(game.QuestionSnapshot{Type: sheets.QuestionTypeNumber, Index: 1, Total: 4, Prompt: "Exact?"}, "en", true)
	if !strings.Contains(numExact, "question 2 of 4") || strings.Contains(numExact, "plus or minus") {
		t.Fatalf("unexpected exact numeric script: %q", numExact)
	}
	mcq5 := game.QuestionSnapshot{
		Type:    sheets.QuestionTypeMCQ,
		Index:   0,
		Total:   1,
		Prompt:  "Five choices",
		Options: []string{"O1", "O2", "O3", "O4", "O5"},
	}
	if s := BuildQuestionScriptWithOptions(mcq5, "en", false); strings.Contains(s, "Option A") {
		t.Fatalf("readOptions=false leaked options: %q", s)
	}
	if s := BuildQuestionScriptWithOptions(mcq5, "en", true); !strings.Contains(s, "Option 5: O5.") {
		t.Fatalf("expected 5th option labeled 5, got %q", s)
	}

	// isAllowedWSOrigin matrix.
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example/ws", nil)
	req.Host = "quiz.example"
	req.Header.Add("Origin", "https://quiz.example")
	req.Header.Add("Origin", "https://quiz.example")
	if isAllowedWSOrigin(req, nil) {
		t.Fatal("multiple Origin headers must be rejected")
	}
	badOrigins := []string{
		"http://quiz.example", // downgrade on HTTPS
		"https://u:p@quiz.example",
		"https://quiz.example/path",
		"https://quiz.example?a=1",
		"https://quiz.example#frag",
		"https://quiz.example:",
		"https://quiz.example:0",
		"https://quiz.example:65536",
		"https://quiz.example:0443",
		"https://quiz.example\u202e",
		"https://quiz.example\xff",
		"https://other.example",
	}
	for _, orig := range badOrigins {
		r2 := httptest.NewRequest(http.MethodGet, "https://quiz.example/ws", nil)
		r2.Host = "quiz.example"
		r2.Header.Set("Origin", orig)
		if isAllowedWSOrigin(r2, []string{"*"}) {
			t.Fatalf("expected origin %q rejected even with wildcard pattern", orig)
		}
	}
	rGlob := httptest.NewRequest(http.MethodGet, "https://quiz.example/ws", nil)
	rGlob.Host = "quiz.example"
	rGlob.Header.Set("Origin", "https://sub.quiz.example")
	if !isAllowedWSOrigin(rGlob, []string{"*.quiz.example"}) {
		t.Fatal("expected glob pattern *.quiz.example to allow sub.quiz.example")
	}
}

func TestVoiceHardenR282ErrorFormattingUnwrapCycleAndStateMachine(t *testing.T) {
	// Sensitive keyword & control redaction.
	for _, kw := range []string{"http", "key", "ws://", "wss://", "bearer", "token", "secret", "credential", "authorization", "password", "cookie", "oauth", "x-goog-"} {
		err := formatGeminiError(&geminiErrorPayload{Code: 400, Message: "bad " + kw + " value"})
		if got := sanitizeClientVoiceError(err); got != "voice service temporarily unavailable" {
			t.Fatalf("expected sensitive keyword %q redacted, got %q", kw, got)
		}
	}
	longErr := formatGeminiError(&geminiErrorPayload{Message: strings.Repeat("a", maxGeminiErrorMsgRunes+50)})
	if len(sanitizeClientVoiceError(longErr)) > len("gemini live error: ")+maxGeminiErrorMsgRunes {
		t.Fatalf("expected long error truncated: len=%d", len(longErr.Error()))
	}
	statusFallback := formatGeminiError(&geminiErrorPayload{Message: "\x00\u202e", Status: "UNAVAILABLE"})
	if !strings.Contains(statusFallback.Error(), "UNAVAILABLE") {
		t.Fatalf("expected Status fallback, got %q", statusFallback.Error())
	}
	unknownFallback := formatGeminiError(&geminiErrorPayload{})
	if !strings.Contains(unknownFallback.Error(), "unknown upstream error") {
		t.Fatalf("expected unknown upstream error fallback, got %q", unknownFallback.Error())
	}

	// hasNonNilGeminiAPIError edge cases including cycle and typed nil.
	var typedNil *geminiAPIError
	if isNonRetryableGeminiError(typedNil) {
		t.Fatal("typed-nil *geminiAPIError must not match")
	}
	c1 := &r282CycleErr{}
	c2 := &r282CycleErr{next: c1}
	c1.next = c2
	if isNonRetryableGeminiError(c1) {
		t.Fatal("cyclic error without geminiAPIError must terminate and return false")
	}
	multi := &r282MultiErr{errs: []error{errors.New("plain"), &geminiAPIError{msg: "stop"}}}
	if !isNonRetryableGeminiError(multi) {
		t.Fatal("expected multi-unwrap match")
	}
	asErr := &r282AsErr{target: &geminiAPIError{msg: "as"}}
	if !isNonRetryableGeminiError(asErr) {
		t.Fatal("expected As() match")
	}
	if isNonRetryableGeminiError(&r282AsErr{target: nil}) {
		t.Fatal("typed-nil As() target must not match")
	}

	// defaultSleep boundaries.
	if err := defaultSleep(nil, 0); err != nil {
		t.Fatalf("nil ctx zero duration sleep failed: %v", err)
	}
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if err := defaultSleep(cCtx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx sleep err=%v", err)
	}
	mCtx, mCancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer mCancel()
	if err := defaultSleep(mCtx, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("mid-sleep cancel err=%v", err)
	}

	// State machine invariants & Stop() from StateError.
	if isValidTransition(StateClosed, StateIdle) || isValidTransition(StateIdle, BridgeState("unknown")) {
		t.Fatal("invalid transitions allowed")
	}
	if !isValidTransition(StateSpeaking, StateSpeaking) {
		t.Fatal("self-transition should be idempotent")
	}
	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "dummy"}, ctrlCh, audioCh, writerDone)
	defer b.Close()
	b.mu.Lock()
	b.transitionLocked(StateError)
	b.resumeHandle = "valid-handle"
	audioCh <- outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2}}
	b.mu.Unlock()
	b.Stop()
	m := b.Metrics()
	if m.State != StateIdle || m.InvalidTransitions != 0 || m.DrainedAudioFrames != 1 || m.Epoch == 0 {
		t.Fatalf("unexpected Stop() from StateError metrics: %+v", m)
	}
	if !r282HasEvent(r282DrainCtrl(ctrlCh), "INTERRUPTED") {
		t.Fatal("expected INTERRUPTED emitted")
	}
}

func TestVoiceHardenR282SetupErrorsResumeHandleMidTurnErrorAndAudioCarry(t *testing.T) {
	mode := "setup_err"
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		// Read setup message.
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		mu.Lock()
		curMode := mode
		mu.Unlock()
		if curMode == "setup_err" {
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{}`))
			_ = conn.Write(ctx, websocket.MessageBinary, []byte{0x01})
			_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":403,"message":"denied"}}`))
			return
		}
		// Send harmless empty JSON + malformed frame before setupComplete.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`not-json`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`))
		// Read client turn.
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		// Invalid + valid resume handle, GoAway, odd PCM + transcript + turnComplete.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"bad handle"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"ok-handle-1"}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"goAway":{"timeLeft":"5s"}}`))
		// Oversized + malformed inline audio reset carry safely.
		oversized := strings.Repeat("A", DefaultMaxAudioBase64Len+4)
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+oversized+`"}}]}}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"!!!bad!!!"}}]}}}`))
		// Odd 3-byte chunk then 1-byte chunk -> emits 2B + 2B aligned frames.
		c1 := base64.StdEncoding.EncodeToString([]byte{1, 2, 3})
		c2 := base64.StdEncoding.EncodeToString([]byte{4})
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+c1+`"}}]}}}`))
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+c2+`"}}]},"outputTranscription":{"text":"hello"},"turnComplete":true}}`))
		// Interrupted + audio + turnComplete drops audio, emits INTERRUPTED & TURN_COMPLETE.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"serverContent":{"interrupted":true,"turnComplete":true,"modelTurn":{"parts":[{"inlineData":{"data":"`+c1+`"}}]}}}`))
		// Mid-turn error + audio skips audio and enters StateError.
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":500,"message":"boom"},"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"`+c2+`"}}]}}}`))
		time.Sleep(150 * time.Millisecond)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "dummy", Endpoint: wsURL, MaxReconnectAttempts: 2, ReconnectBaseBackoff: time.Millisecond, ReconnectMaxBackoff: 2 * time.Millisecond}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Setup error is non-retryable and clears resumeHandle.
	b.mu.Lock()
	b.resumeHandle = "stale-handle"
	b.mu.Unlock()
	if err := b.Speak(context.Background(), "en", DefaultVoice, "hi", 0, 1); !isNonRetryableGeminiError(err) {
		t.Fatalf("expected non-retryable setup error, got %v", err)
	}
	if b.Metrics().State != StateError || b.Metrics().ReconnectAttempts != 0 {
		t.Fatalf("unexpected setup error metrics: %+v", b.Metrics())
	}

	mu.Lock()
	mode = "stream"
	mu.Unlock()
	if err := b.Speak(context.Background(), "en", DefaultVoice, "hi again", 0, 2); err != nil {
		t.Fatalf("Speak stream mode failed: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m := b.Metrics()
		if m.State == StateError && m.OversizedAudioFrames >= 1 && m.MalformedAudioFrames >= 1 && m.InterruptCount >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	m := b.Metrics()
	if m.OversizedAudioFrames < 1 || m.MalformedAudioFrames < 1 || m.MalformedJSONFrames < 1 || m.InterruptCount < 1 {
		t.Fatalf("missing expected upstream counters: %+v", m)
	}
	ctrlEvs := r282DrainCtrl(ctrlCh)
	for _, want := range []string{"SPEAKING_START", "TURN_COMPLETE", "INTERRUPTED", "ERROR"} {
		if !r282HasEvent(ctrlEvs, want) {
			t.Fatalf("missing control event %s in %v", want, ctrlEvs)
		}
	}
	b.mu.Lock()
	gotHandle := b.resumeHandle
	b.mu.Unlock()
	if gotHandle != "ok-handle-1" {
		t.Fatalf("expected valid resume handle retained, got %q", gotHandle)
	}

	// Verify HandleWS HTTP guard matrix.
	hub := game.NewHub(5*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(r282VoiceQuiz())
	signer, err := auth.NewSigner("dummy-signing-val-r282-32bytes")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	playerTok := signer.SignPlayer(room.Code, "p1")
	hostTok := signer.SignHost(room.Code)

	var nilSvc *Service
	rec := httptest.NewRecorder()
	nilSvc.HandleWS(hub, signer)(rec, httptest.NewRequest(http.MethodGet, "/ws", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil svc ws got %d", rec.Code)
	}

	disabledSvc := NewService(Config{MaxConnsPerRoom: 1, MaxGlobalConns: 1})
	defer disabledSvc.Close()
	cases := []struct {
		name string
		h    http.HandlerFunc
		url  string
		hdr  map[string]string
		want int
	}{
		{"bad_origin", disabledSvc.HandleWS(hub, signer), "http://quiz.example/ws?room=" + room.Code, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"nil_hub", disabledSvc.HandleWS(nil, signer), "http://quiz.example/ws?room=" + room.Code, nil, http.StatusNotFound},
		{"missing_room", disabledSvc.HandleWS(hub, signer), "http://quiz.example/ws?room=NOPE99", nil, http.StatusNotFound},
		{"no_auth", disabledSvc.HandleWS(hub, signer), "http://quiz.example/ws?room=" + room.Code, nil, http.StatusUnauthorized},
		{"player_role", disabledSvc.HandleWS(hub, signer), "http://quiz.example/ws?room=" + room.Code + "&token=" + playerTok, nil, http.StatusForbidden},
		{"disabled_key", disabledSvc.HandleWS(hub, signer), "http://quiz.example/ws?room=" + room.Code + "&token=" + hostTok, nil, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		rRec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		req.Host = "quiz.example"
		for k, v := range tc.hdr {
			req.Header.Set(k, v)
		}
		tc.h(rRec, req)
		if rRec.Code != tc.want {
			t.Fatalf("case %s: got %d want %d", tc.name, rRec.Code, tc.want)
		}
	}

	// Closed room registered in hub returns 410 Gone.
	closedRoom, err := hub.CreateRoom(r282VoiceQuiz())
	if err != nil {
		t.Fatalf("CreateRoom closedRoom: %v", err)
	}
	closedRoom.Stop()
	closedTok := signer.SignHost(closedRoom.Code)
	cRec := httptest.NewRecorder()
	cReq := httptest.NewRequest(http.MethodGet, "http://quiz.example/ws?room="+closedRoom.Code+"&token="+closedTok, nil)
	cReq.Host = "quiz.example"
	disabledSvc.HandleWS(hub, signer)(cRec, cReq)
	if cRec.Code != http.StatusGone {
		t.Fatalf("closed room got %d want 410", cRec.Code)
	}
	// Pre-populate capacity tests on an active room.
	capSvc := NewService(Config{APIKey: "dummy", MaxConnsPerRoom: 1, MaxGlobalConns: 2})
	defer capSvc.Close()
	if err := capSvc.acquireSessionSlot(room.Code); err != nil {
		t.Fatalf("acquireSlot: %v", err)
	}
	rRec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://quiz.example/ws?room="+room.Code+"&token="+hostTok, nil)
	req.Host = "quiz.example"
	capSvc.HandleWS(hub, signer)(rRec, req)
	if rRec.Code != http.StatusTooManyRequests {
		t.Fatalf("room cap got %d want 429", rRec.Code)
	}
	room2, _ := hub.CreateRoom(r282VoiceQuiz())
	hostTok2 := signer.SignHost(room2.Code)
	if err := capSvc.acquireSessionSlot(room2.Code); err != nil {
		t.Fatalf("acquireSlot room2: %v", err)
	}
	rRec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://quiz.example/ws?room="+room2.Code+"&token="+hostTok2, nil)
	req.Host = "quiz.example"
	capSvc.HandleWS(hub, signer)(rRec, req)
	if rRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("global cap got %d want 503", rRec.Code)
	}
	capSvc.releaseSlot(room.Code)
	capSvc.wg.Done()
	capSvc.releaseSlot(room2.Code)
	capSvc.wg.Done()
}

func TestVoiceHardenR282ConcurrentHandleWSRoomCloseTurnRateAndBridgeRace(t *testing.T) {
	nowMu := sync.Mutex{}
	now := time.Unix(1700000000, 0)
	svc := NewService(Config{
		APIKey:          "dummy",
		MaxConnsPerRoom: 2,
		MaxGlobalConns:  4,
		TurnBurst:       3,
		TurnInterval:    time.Second,
		Clock: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return now
		},
	})
	defer svc.Close()

	// Exercise >512 turn buckets + backwards clock skew under -race.
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 120 {
				nowMu.Lock()
				if i%10 == 0 {
					now = now.Add(-500 * time.Millisecond) // backwards skew
				} else {
					now = now.Add(200 * time.Millisecond)
				}
				nowMu.Unlock()
				_ = svc.allowTurn(fmt.Sprintf("ROOM-%d-%d", id, i))
			}
		}(g)
	}

	// Offline WS bridge concurrent Speak/Stop/Metrics/Transitions/State with active drainer.
	ctrlCh := make(chan outFrame, 64)
	audioCh := make(chan outFrame, 64)
	writerDone := make(chan struct{})
	drainStop := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		for {
			select {
			case <-drainStop:
				return
			case <-ctrlCh:
			case <-audioCh:
			}
		}
	}()
	b := newUpstreamBridge(Config{APIKey: "dummy", Endpoint: "ws://127.0.0.1:1/unreachable", MaxReconnectAttempts: -1}, ctrlCh, audioCh, writerDone)
	var bWG sync.WaitGroup
	for range 4 {
		bWG.Add(1)
		go func() {
			defer bWG.Done()
			for range 15 {
				_ = b.Speak(context.Background(), "en", DefaultVoice, "test", 0, 1)
				b.Stop()
				_ = b.Metrics()
				_ = b.Transitions()
				_ = b.State()
			}
		}()
	}
	bWG.Wait()
	b.Close()
	b.Close() // idempotent
	close(drainStop)
	<-drainDone
	wg.Wait()

	// HandleWS closes cleanly when room stops.
	hub := game.NewHub(5*time.Minute, time.Hour)
	defer hub.Close()
	room, _ := hub.CreateRoom(r282VoiceQuiz())
	signer, err := auth.NewSigner("dummy-signing-val-r282-32bytes")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	wsSrv := httptest.NewServer(svc.HandleWS(hub, signer))
	defer wsSrv.Close()

	wsEndpoint := "ws" + strings.TrimPrefix(wsSrv.URL, "http") + "?room=" + room.Code + "&token=" + hostTok
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, wsEndpoint, nil)
	if err != nil {
		t.Fatalf("dial HandleWS: %v", err)
	}
	defer c.CloseNow()
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"PING"}`))
	_ = c.Write(ctx, websocket.MessageText, []byte(`{bad`))
	_ = c.Write(ctx, websocket.MessageBinary, []byte{1, 2})
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"SPEAK_REVEAL","question_index":0}`))
	_ = c.Write(ctx, websocket.MessageText, []byte(`{"type":"STOP"}`))
	room.Stop()
	// Drain until closed.
	for range 10 {
		if _, _, err := c.Read(ctx); err != nil {
			break
		}
	}
	svc.Close()
	svc.roomMu.Lock()
	total := svc.totalConns
	svc.roomMu.Unlock()
	if total != 0 {
		t.Fatalf("expected all voice slots released, got %d", total)
	}
}
