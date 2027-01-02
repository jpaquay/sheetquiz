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
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceHardenR252NilServiceSlotPrecedenceAndConfigFromEnv(t *testing.T) {
	// Nil *Service guards across all lifecycle and HTTP methods.
	var nilSvc *Service
	nilSvc.Close()
	if !nilSvc.isClosed() || nilSvc.beginSession() || nilSvc.allowTurn("AB23CD") {
		t.Fatal("expected nil Service guards to fail closed")
	}
	nilSvc.releaseSlot("AB23CD")
	if err := nilSvc.acquireSlot("AB23CD"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("nil acquireSlot = %v, want errGlobalVoiceCapReached", err)
	}
	if err := nilSvc.acquireSessionSlot("AB23CD"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("nil acquireSessionSlot = %v, want errGlobalVoiceCapReached", err)
	}
	rec := httptest.NewRecorder()
	nilSvc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil HandleStatus = %d, want 503", rec.Code)
	}
	wsRec := httptest.NewRecorder()
	nilSvc.HandleWS(nil, nil)(wsRec, httptest.NewRequest(http.MethodGet, "/api/voice/ws", nil))
	if wsRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil HandleWS = %d, want 503", wsRec.Code)
	}

	// Manually constructed Service initializes nil roomConns map and checks cap vs closed precedence.
	manual := &Service{
		cfg: Config{
			MaxConnsPerRoom: 1,
			MaxGlobalConns:  1,
		},
		closed: true,
	}
	manual.totalConns = 1
	if err := manual.acquireSlot("AB23CD"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("acquireSlot precedence = %v, want errGlobalVoiceCapReached", err)
	}
	if err := manual.acquireSessionSlot("AB23CD"); !errors.Is(err, errVoiceServiceClosed) {
		t.Fatalf("acquireSessionSlot precedence = %v, want errVoiceServiceClosed", err)
	}
	manual.closed = false
	manual.totalConns = 0
	if err := manual.acquireSessionSlot("AB23CD"); err != nil {
		t.Fatalf("acquireSessionSlot lazy map init failed: %v", err)
	}
	manual.releaseSlot("AB23CD")
	manual.releaseSlot("AB23CD") // underflow guard
	manual.wg.Done()
	if manual.totalConns != 0 || len(manual.roomConns) != 0 {
		t.Fatalf("unexpected counts after releaseSlot underflow: total=%d map=%v", manual.totalConns, manual.roomConns)
	}

	// NewService preserves negative MaxReconnectAttempts, caps above max, and strips blank origin patterns.
	svcNeg := NewService(Config{
		MaxReconnectAttempts:  -2,
		AllowedOriginPatterns: []string{"  ", "*.example.test ", ""},
	})
	defer svcNeg.Close()
	if svcNeg.cfg.MaxReconnectAttempts != -2 {
		t.Fatalf("negative MaxReconnectAttempts = %d, want -2", svcNeg.cfg.MaxReconnectAttempts)
	}
	if len(svcNeg.cfg.AllowedOriginPatterns) != 1 || svcNeg.cfg.AllowedOriginPatterns[0] != "*.example.test" {
		t.Fatalf("AllowedOriginPatterns = %v, want [*.example.test]", svcNeg.cfg.AllowedOriginPatterns)
	}
	svcCap := NewService(Config{MaxReconnectAttempts: MaxAllowedReconnectAttempts + 5})
	defer svcCap.Close()
	if svcCap.cfg.MaxReconnectAttempts != MaxAllowedReconnectAttempts {
		t.Fatalf("capped MaxReconnectAttempts = %d, want %d", svcCap.cfg.MaxReconnectAttempts, MaxAllowedReconnectAttempts)
	}

	// ConfigFromEnv fallback order and defaults (dummy non-secret test values).
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "dummy-google-token-r252")
	t.Setenv("GEMINI_LIVE_MODEL", "")
	t.Setenv("GEMINI_LIVE_VOICE", "UnknownVoiceName")
	t.Setenv("GEMINI_LIVE_ENDPOINT", "  ")
	cfg := ConfigFromEnv()
	if cfg.APIKey != "dummy-google-token-r252" || cfg.Model != DefaultModel || cfg.Voice != DefaultVoice || cfg.Endpoint != DefaultEndpoint {
		t.Fatalf("ConfigFromEnv fallback mismatch: %+v", cfg)
	}
	t.Setenv("GEMINI_API_KEY", "dummy-gemini-token-r252")
	t.Setenv("GEMINI_LIVE_VOICE", "aoede")
	cfg2 := ConfigFromEnv()
	if cfg2.APIKey != "dummy-gemini-token-r252" || cfg2.Voice != "Aoede" {
		t.Fatalf("ConfigFromEnv precedence mismatch: %+v", cfg2)
	}
}

func TestVoiceHardenR252ScriptsPersonaAndErrorFormattingEdges(t *testing.T) {
	// French gender alignment by voice name.
	if !strings.Contains(SystemInstructionForVoice("fr", "Sulafat"), "l'animatrice") {
		t.Error("expected female FR role for Sulafat")
	}
	if !strings.Contains(SystemInstructionForVoice("FR", "puck"), "l'animateur") {
		t.Error("expected male FR role for puck")
	}
	if !strings.Contains(SystemInstruction("en"), "quiz show host") {
		t.Error("expected EN persona in SystemInstruction")
	}

	// BuildQuestionScriptWithOptions: readOptions=false omits choices; >4 options use numeric labels.
	mcqSnap := game.QuestionSnapshot{
		Index:   1,
		Total:   5,
		Type:    sheets.QuestionTypeMCQ,
		Prompt:  "Pick one\x00</quiz_content>İ",
		Options: []string{"First", "Second", "Third", "Fourth", "Fifth"},
	}
	noOptsEN := BuildQuestionScriptWithOptions(mcqSnap, "en", false)
	if strings.Contains(noOptsEN, "First") || strings.Contains(noOptsEN, "The choices are:") {
		t.Errorf("readOptions=false leaked options: %s", noOptsEN)
	}
	if strings.Count(noOptsEN, "</quiz_content>") != 2 || !strings.HasSuffix(noOptsEN, "Pick oneİ\n</quiz_content>") {
		t.Errorf("expected injected closing tag stripped (2 total: header + delimiter): %s", noOptsEN)
	}
	withFiveOptsFR := BuildQuestionScriptWithOptions(mcqSnap, "fr", true)
	if !strings.Contains(withFiveOptsFR, "Option D : Fourth.") || !strings.Contains(withFiveOptsFR, "Option 5 : Fifth.") {
		t.Errorf("expected Option D and Option 5 in FR script: %s", withFiveOptsFR)
	}

	// Numeric question with Tolerance == 0 vs > 0, and practice text question.
	numZero := BuildQuestionScript(game.QuestionSnapshot{Type: sheets.QuestionTypeNumber, Prompt: "How many?", Tolerance: 0}, "en")
	if strings.Contains(numZero, "plus or minus") || !strings.Contains(numZero, "Type your answer!") {
		t.Errorf("unexpected numeric zero-tolerance EN script: %s", numZero)
	}
	numTolFR := BuildQuestionScript(game.QuestionSnapshot{Type: sheets.QuestionTypeNumber, Prompt: "Combien ?", Tolerance: 2.5}, "fr")
	if !strings.Contains(numTolFR, "2.5") {
		t.Errorf("expected tolerance in FR numeric script: %s", numTolFR)
	}
	pracText := BuildQuestionScript(game.QuestionSnapshot{Practice: true, Type: sheets.QuestionTypeText, Prompt: "Warmup?"}, "fr")
	if !strings.Contains(pracText, "question d'essai") || !strings.Contains(pracText, "Écrivez votre réponse") {
		t.Errorf("unexpected practice text FR script: %s", pracText)
	}

	// BuildRevealScript edge cases.
	if _, err := BuildRevealScript(game.QuestionSnapshot{Revealed: false}, "en"); err == nil {
		t.Error("expected error when Revealed == false")
	}
	revNegIdx, err := BuildRevealScript(game.QuestionSnapshot{
		Revealed:      true,
		Type:          sheets.QuestionTypeMCQ,
		CorrectIndex:  -1,
		CorrectAnswer: "Mystery",
	}, "en")
	if err != nil || strings.Contains(revNegIdx, "option ") {
		t.Errorf("CorrectIndex=-1 reveal unexpected: (%q, %v)", revNegIdx, err)
	}
	revOOB, err := BuildRevealScript(game.QuestionSnapshot{
		Revealed:      true,
		Type:          sheets.QuestionTypeMCQ,
		CorrectIndex:  4,
		CorrectAnswer: "Fifth",
	}, "fr")
	if err != nil || !strings.Contains(revOOB, "option , Fifth") {
		t.Errorf("CorrectIndex=4 reveal unexpected: (%q, %v)", revOOB, err)
	}

	// formatGeminiError and sanitizeClientVoiceError.
	if err := formatGeminiError(&geminiErrorPayload{Code: 429, Message: "\x00  ", Status: "RESOURCE_EXHAUSTED\x7f"}); err == nil ||
		err.Error() != "gemini live error (429): RESOURCE_EXHAUSTED" {
		t.Errorf("formatGeminiError status fallback = %v", err)
	}
	if err := formatGeminiError(&geminiErrorPayload{}); err == nil || err.Error() != "gemini live error: unknown upstream error" {
		t.Errorf("formatGeminiError empty fallback = %v", err)
	}
	if got := sanitizeClientVoiceError(nil); got != "" {
		t.Errorf("sanitizeClientVoiceError(nil) = %q", got)
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error (400): bad request")); got != "gemini live error (400): bad request" {
		t.Errorf("expected safe gemini error passthrough, got %q", got)
	}
	for _, secretish := range []error{
		errors.New("gemini live error: invalid api key"),
		errors.New("gemini live error: see https://internal.example.test"),
		errors.New("dial tcp timeout"),
	} {
		if got := sanitizeClientVoiceError(secretish); got != "voice service temporarily unavailable" {
			t.Errorf("expected redaction for %q, got %q", secretish, got)
		}
	}
}

func TestVoiceHardenR252ControlQueueCancellationAndPCMChunking(t *testing.T) {
	// sendControlFrameForEpochCtx unblock paths: canceled ctx, bumpEpoch, writerDone, Close.
	ctrlCh := make(chan outFrame, 1)
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)

	// Fill ctrlCh so subsequent epoch-scoped sends enter the slow path.
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"fill":true}`)}

	// 1. Pre-canceled context returns false immediately.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	if b.sendControlFrameForEpochCtx(preCtx, outFrame{data: []byte("x")}, 0) {
		t.Fatal("expected pre-canceled ctx send to return false")
	}

	// 2. Blocked epoch-scoped send unblocks on bumpEpochLocked() and increments staleFramesDropped.
	b.mu.Lock()
	ep := b.epoch + 1
	b.epoch = ep
	b.mu.Unlock()
	unblockEpoch := make(chan bool, 1)
	go func() {
		unblockEpoch <- b.sendControlFrameForEpochCtx(context.Background(), outFrame{data: []byte("stale")}, ep)
	}()
	time.Sleep(15 * time.Millisecond)
	b.mu.Lock()
	b.bumpEpochLocked()
	b.mu.Unlock()
	if <-unblockEpoch {
		t.Fatal("expected bumped-epoch control send to return false")
	}
	if b.Metrics().StaleFramesDropped == 0 {
		t.Fatal("expected StaleFramesDropped incremented")
	}

	// 3. Blocked send unblocks on context cancellation.
	waitCtx, waitCancel := context.WithCancel(context.Background())
	unblockCtx := make(chan bool, 1)
	go func() {
		unblockCtx <- b.sendControlFrameForEpochCtx(waitCtx, outFrame{data: []byte("ctx")}, 0)
	}()
	time.Sleep(15 * time.Millisecond)
	waitCancel()
	if <-unblockCtx {
		t.Fatal("expected canceled control send to return false")
	}

	// 4. Blocked send unblocks on writerDone close.
	unblockWriter := make(chan bool, 1)
	go func() {
		unblockWriter <- b.sendControlFrameForEpochCtx(context.Background(), outFrame{data: []byte("wd")}, 0)
	}()
	time.Sleep(15 * time.Millisecond)
	close(writerDone)
	if <-unblockWriter {
		t.Fatal("expected writerDone control send to return false")
	}

	// 5. Blocked send unblocks on bridge.Close() (doneCh).
	writerDone2 := make(chan struct{})
	b2 := newUpstreamBridge(Config{}, ctrlCh, nil, writerDone2)
	unblockClose := make(chan bool, 1)
	go func() {
		unblockClose <- b2.sendControlFrameForEpochCtx(context.Background(), outFrame{data: []byte("cl")}, 0)
	}()
	time.Sleep(15 * time.Millisecond)
	b2.Close()
	if <-unblockClose {
		t.Fatal("expected Close control send to return false")
	}

	// nil audioCh increments droppedAudioFrames cleanly.
	b3 := newUpstreamBridge(Config{}, make(chan outFrame, 4), nil, make(chan struct{}))
	if b3.sendAudioFrameForEpoch(outFrame{data: []byte{1, 2}}, 0) {
		t.Fatal("expected nil audioCh send to return false")
	}
	if b3.Metrics().DroppedAudioFrames != 1 {
		t.Fatalf("DroppedAudioFrames = %d, want 1", b3.Metrics().DroppedAudioFrames)
	}
	b3.Close()

	// sendBinaryForEpoch: empty no-op, odd increments malformed+dropped, >DefaultMaxPCMFrameBytes splits evenly.
	if maxPCMChunkSize(0) != DefaultMaxPCMFrameBytes || maxPCMChunkSize(-1) != DefaultMaxPCMFrameBytes ||
		maxPCMChunkSize(1) != 2 || maxPCMChunkSize(3) != 2 || maxPCMChunkSize(1025) != 1024 {
		t.Fatal("unexpected maxPCMChunkSize results")
	}
	bigAudioCh := make(chan outFrame, 8)
	b4 := newUpstreamBridge(Config{}, make(chan outFrame, 8), bigAudioCh, make(chan struct{}))
	defer b4.Close()
	b4.sendBinaryForEpoch(nil, 0)
	b4.sendBinaryForEpoch([]byte{1, 2, 3}, 0)
	if m := b4.Metrics(); m.MalformedAudioFrames != 1 || m.DroppedAudioFrames != 1 {
		t.Fatalf("odd PCM metrics = malformed:%d dropped:%d, want 1/1", m.MalformedAudioFrames, m.DroppedAudioFrames)
	}
	largePCM := make([]byte, DefaultMaxPCMFrameBytes+4)
	for i := range largePCM {
		largePCM[i] = byte(i % 251)
	}
	b4.sendBinaryForEpoch(largePCM, 0)
	var reassembled []byte
	for len(bigAudioCh) > 0 {
		f := <-bigAudioCh
		if len(f.data)%2 != 0 || len(f.data) > DefaultMaxPCMFrameBytes {
			t.Fatalf("bad chunk size %d", len(f.data))
		}
		reassembled = append(reassembled, f.data...)
	}
	if !bytes.Equal(reassembled, largePCM) {
		t.Fatal("reassembled PCM does not match original")
	}

	// emitSpeakingStart omits request_id when 0 and includes it when non-zero.
	ctrlStart := make(chan outFrame, 4)
	b5 := newUpstreamBridge(Config{}, ctrlStart, make(chan outFrame, 4), make(chan struct{}))
	defer b5.Close()
	b5.emitSpeakingStart(0, "Puck", "en", 0)
	b5.emitSpeakingStart(2, "Aoede", "fr", 42)
	var m1, m2 map[string]any
	_ = json.Unmarshal((<-ctrlStart).data, &m1)
	_ = json.Unmarshal((<-ctrlStart).data, &m2)
	if _, hasReqID := m1["request_id"]; hasReqID {
		t.Fatalf("expected request_id omitted when 0: %+v", m1)
	}
	if m2["request_id"] != float64(42) {
		t.Fatalf("expected request_id=42, got %+v", m2)
	}
}

func TestVoiceHardenR252LoopbackSetupCarryResetAndRetryPaths(t *testing.T) {
	var mode atomic.Int32 // 0=ok+unknownSetup+carryReset, 1=nonRetryableError, 2=transientFail
	var serverConns atomic.Int32
	var receivedModel atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.CloseNow()
		serverConns.Add(1)

		ctx := r.Context()
		_, setupRaw, err := c.Read(ctx)
		if err != nil {
			return
		}
		var setupDoc struct {
			Setup struct {
				Model string `json:"model"`
			} `json:"setup"`
		}
		if json.Unmarshal(setupRaw, &setupDoc) == nil {
			receivedModel.Store(setupDoc.Setup.Model)
		}

		switch mode.Load() {
		case 1:
			_ = c.Write(ctx, websocket.MessageText, []byte(`{"error":{"code":403,"message":"forbidden"}}`))
			return
		case 2:
			_ = c.Close(websocket.StatusInternalError, "transient")
			return
		}

		// Send unknown valid JSON frame before setupComplete; must NOT increment MalformedJSONFrames.
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"ignored":"hello"}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"setupComplete":{}}`))

		// Read first turn.
		if _, _, err := c.Read(ctx); err != nil {
			return
		}

		// Valid resume handle followed by invalid handle (contains space); valid one must stay intact.
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"valid-handle-r252"}}`))
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"bad handle with space"}}`))

		// Send 1 odd byte, then 1 odd byte (forms [0x11, 0x22]), then 1 odd byte + malformed b64 (resets carry),
		// then clean 2-byte frame [0x33, 0x44] which must arrive uncorrupted!
		p1 := base64.StdEncoding.EncodeToString([]byte{0x11})
		p2 := base64.StdEncoding.EncodeToString([]byte{0x22})
		p3 := base64.StdEncoding.EncodeToString([]byte{0x99})
		p4 := base64.StdEncoding.EncodeToString([]byte{0x33, 0x44})
		turnMsg := `{"serverContent":{"modelTurn":{"parts":[` +
			`{"inlineData":{"data":"` + p1 + `"}},` +
			`{"inlineData":{"data":"` + p2 + `"}},` +
			`{"inlineData":{"data":"` + p3 + `"}},` +
			`{"inlineData":{"data":"!!!not-base64!!!"}},` +
			`{"inlineData":{"data":"` + p4 + `"}}` +
			`]},"turnComplete":true}}`
		_ = c.Write(ctx, websocket.MessageText, []byte(turnMsg))
		time.Sleep(80 * time.Millisecond)
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	// Mode 0: model already prefixed with "models/" is not double-prefixed; carry reset works cleanly.
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	b := newUpstreamBridge(Config{
		APIKey:               "dummy-key-r252",
		Model:                "models/gemini-test-r252",
		Endpoint:             wsURL,
		MaxReconnectAttempts: 2,
		ReconnectBaseBackoff: time.Millisecond,
		ReconnectMaxBackoff:  5 * time.Millisecond,
	}, ctrlCh, audioCh, make(chan struct{}))

	if err := b.Speak(context.Background(), "en", "Puck", "hello", 0, 1); err != nil {
		t.Fatalf("Speak mode 0 failed: %v", err)
	}
	if got, _ := receivedModel.Load().(string); got != "models/gemini-test-r252" {
		t.Fatalf("setup model = %q, want models/gemini-test-r252", got)
	}
	var gotPCM [][]byte
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && len(gotPCM) < 2 {
		select {
		case f := <-audioCh:
			if f.msgType == websocket.MessageBinary {
				gotPCM = append(gotPCM, f.data)
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	if len(gotPCM) != 2 || !bytes.Equal(gotPCM[0], []byte{0x11, 0x22}) || !bytes.Equal(gotPCM[1], []byte{0x33, 0x44}) {
		t.Fatalf("unexpected aligned PCM chunks: %x", gotPCM)
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		h := b.resumeHandle
		b.mu.Unlock()
		if h == "valid-handle-r252" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if m := b.Metrics(); m.MalformedJSONFrames != 0 || m.MalformedAudioFrames != 1 {
		t.Fatalf("unexpected metrics: malformedJSON=%d malformedAudio=%d", m.MalformedJSONFrames, m.MalformedAudioFrames)
	}
	b.mu.Lock()
	savedHandle := b.resumeHandle
	b.mu.Unlock()
	if savedHandle != "valid-handle-r252" {
		t.Fatalf("resumeHandle = %q, want valid-handle-r252", savedHandle)
	}
	b.Close()

	// Mode 1: non-retryable geminiAPIError on first dial skips retries and clears resumeHandle.
	mode.Store(1)
	bErr := newUpstreamBridge(Config{
		APIKey:               "dummy-key-r252",
		Endpoint:             wsURL,
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: time.Millisecond,
		ReconnectMaxBackoff:  5 * time.Millisecond,
	}, make(chan outFrame, 16), make(chan outFrame, 16), make(chan struct{}))
	bErr.mu.Lock()
	bErr.resumeHandle = "stale-handle-r252"
	bErr.mu.Unlock()
	if err := bErr.Speak(context.Background(), "en", "Puck", "hello", 0, 2); !isNonRetryableGeminiError(err) {
		t.Fatalf("expected non-retryable error, got %v", err)
	}
	mErr := bErr.Metrics()
	if mErr.State != StateError || mErr.ReconnectAttempts != 0 || mErr.ReconnectFailures != 0 {
		t.Fatalf("unexpected non-retryable metrics: %+v", mErr)
	}
	bErr.mu.Lock()
	clearedHandle := bErr.resumeHandle
	bErr.mu.Unlock()
	if clearedHandle != "" {
		t.Fatalf("expected resumeHandle cleared on non-retryable error, got %q", clearedHandle)
	}
	bErr.Close()

	// Mode 2a: negative MaxReconnectAttempts disables retries on transient error.
	mode.Store(2)
	bNoRetry := newUpstreamBridge(Config{
		APIKey:               "dummy-key-r252",
		Endpoint:             wsURL,
		MaxReconnectAttempts: -1,
		ReconnectBaseBackoff: time.Millisecond,
		ReconnectMaxBackoff:  5 * time.Millisecond,
	}, make(chan outFrame, 16), make(chan outFrame, 16), make(chan struct{}))
	if err := bNoRetry.Speak(context.Background(), "en", "Puck", "hello", 0, 3); err == nil {
		t.Fatal("expected error with transient failure")
	}
	mNoRetry := bNoRetry.Metrics()
	if mNoRetry.ReconnectAttempts != 0 || mNoRetry.ReconnectFailures != 1 || mNoRetry.State != StateError {
		t.Fatalf("unexpected negative-retry metrics: %+v", mNoRetry)
	}
	bNoRetry.Close()

	// Mode 2b: context canceled inside sleepFn during retry backoff resets state to StateIdle without incrementing ReconnectFailures.
	sleepCtx, sleepCancel := context.WithCancel(context.Background())
	bSleepCancel := newUpstreamBridge(Config{
		APIKey:               "dummy-key-r252",
		Endpoint:             wsURL,
		MaxReconnectAttempts: 3,
		ReconnectBaseBackoff: time.Second,
		ReconnectMaxBackoff:  2 * time.Second,
		Sleep: func(ctx context.Context, d time.Duration) error {
			sleepCancel()
			return ctx.Err()
		},
	}, make(chan outFrame, 16), make(chan outFrame, 16), make(chan struct{}))
	if err := bSleepCancel.Speak(sleepCtx, "en", "Puck", "hello", 0, 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from sleepFn, got %v", err)
	}
	mSleep := bSleepCancel.Metrics()
	if mSleep.State != StateIdle || mSleep.ReconnectAttempts != 1 || mSleep.ReconnectFailures != 0 {
		t.Fatalf("unexpected sleep-cancel metrics: %+v", mSleep)
	}
	bSleepCancel.Close()
}

func TestVoiceHardenR252ConcurrentSlotsAndBridgeRace(t *testing.T) {
	svc := NewService(Config{
		APIKey:          "dummy-key-r252",
		MaxConnsPerRoom: 3,
		MaxGlobalConns:  6,
		TurnBurst:       4,
		TurnInterval:    50 * time.Millisecond,
	})
	defer svc.Close()

	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := "AB23CD"
			if id%2 == 1 {
				room = "EF45GH"
			}
			for i := 0; i < 40; i++ {
				if err := svc.acquireSessionSlot(room); err == nil {
					_ = svc.allowTurn(room)
					_ = svc.isClosed()
					svc.releaseSlot(room)
					svc.wg.Done()
				}
				rec := httptest.NewRecorder()
				svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
			}
		}(g)
	}
	wg.Wait()

	// Concurrent bridge frame/state/metrics race.
	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	stopDrain := make(chan struct{})
	go func() {
		for {
			select {
			case <-ctrlCh:
			case <-audioCh:
			case <-stopDrain:
				return
			}
		}
	}()
	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	var bwg sync.WaitGroup
	for g := 0; g < 8; g++ {
		bwg.Add(1)
		go func(id int) {
			defer bwg.Done()
			for i := 0; i < 50; i++ {
				switch (id + i) % 4 {
				case 0:
					b.sendBinaryForEpoch([]byte{1, 2, 3, 4}, 0)
				case 1:
					b.sendStatusForEpoch("idle", "", 0)
				case 2:
					b.Stop()
				default:
					_ = b.Metrics()
					_ = b.Transitions()
					_ = b.State()
				}
			}
		}(g)
	}
	bwg.Wait()
	b.Close()
	close(stopDrain)
}
