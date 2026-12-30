package voice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestConfigFromEnvAndCloseNil(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_LIVE_MODEL", "")
	t.Setenv("GEMINI_LIVE_VOICE", "")
	t.Setenv("GEMINI_LIVE_ENDPOINT", "")

	cfg := ConfigFromEnv()
	if cfg.Enabled() || cfg.Model != DefaultModel || cfg.Voice != DefaultVoice || cfg.Endpoint != DefaultEndpoint {
		t.Fatalf("unexpected default ConfigFromEnv: %+v", cfg)
	}

	t.Setenv("GOOGLE_API_KEY", "google-fallback")
	t.Setenv("GEMINI_LIVE_MODEL", "custom-model")
	t.Setenv("GEMINI_LIVE_VOICE", "aoede")
	t.Setenv("GEMINI_LIVE_ENDPOINT", "wss://custom.example.com/ws")
	cfg = ConfigFromEnv()
	if cfg.APIKey != "google-fallback" || cfg.Model != "custom-model" || cfg.Voice != "Aoede" || cfg.Endpoint != "wss://custom.example.com/ws" {
		t.Fatalf("unexpected custom ConfigFromEnv: %+v", cfg)
	}

	t.Setenv("GEMINI_API_KEY", "gemini-primary")
	cfg = ConfigFromEnv()
	if cfg.APIKey != "gemini-primary" {
		t.Fatalf("expected GEMINI_API_KEY to take precedence, got %q", cfg.APIKey)
	}

	// Nil receiver Close must be safe.
	var nilSvc *Service
	nilSvc.Close()
}

func TestAllowTurnEvictionAndReleaseSlot(t *testing.T) {
	s := NewService(Config{
		TurnBurst:    2,
		TurnInterval: time.Hour,
	})
	defer s.Close()

	// Seed 512 entries: half stale, half fresh to exercise stale cleanup.
	now := time.Now()
	for i := range 256 {
		s.roomTurns["OLD"+string(rune('A'+i%26))+string(rune('0'+i/26))] = &turnBucket{
			tokens:   1,
			lastSeen: now.Add(-time.Hour),
		}
		s.roomTurns["NEW"+string(rune('A'+i%26))+string(rune('0'+i/26))] = &turnBucket{
			tokens:   1,
			lastSeen: now,
		}
	}
	if !s.allowTurn("ROOM_FRESH") {
		t.Fatal("expected first turn allowed")
	}
	if !s.allowTurn("ROOM_FRESH") {
		t.Fatal("expected second turn allowed")
	}
	if s.allowTurn("ROOM_FRESH") {
		t.Fatal("expected third turn rate-limited")
	}

	// Seed 512 fresh entries to trigger non-stale eviction branch.
	s.roomTurns = make(map[string]*turnBucket, 512)
	for i := range 512 {
		s.roomTurns["HOT"+string(rune(i))] = &turnBucket{tokens: 1, lastSeen: now}
	}
	if !s.allowTurn("HOT_EXTRA") {
		t.Fatal("expected allowTurn to succeed after evicting one hot bucket")
	}

	// releaseSlot edge cases (decrement > 1, delete at 1, safe at 0).
	s.totalConns = 2
	s.roomConns["R1"] = 2
	s.releaseSlot("R1")
	if s.roomConns["R1"] != 1 || s.totalConns != 1 {
		t.Fatalf("releaseSlot mismatch: room=%d total=%d", s.roomConns["R1"], s.totalConns)
	}
	s.releaseSlot("R1")
	if _, exists := s.roomConns["R1"]; exists || s.totalConns != 0 {
		t.Fatalf("releaseSlot should delete room entry: exists=%v total=%d", exists, s.totalConns)
	}
	s.releaseSlot("R1")
}

func TestBuildScriptsAllBranches(t *testing.T) {
	numNoTol := game.QuestionSnapshot{
		Index:     0,
		Total:     2,
		Type:      sheets.QuestionTypeNumber,
		Prompt:    "How many?",
		Tolerance: 0,
	}
	if got := BuildQuestionScriptWithOptions(numNoTol, "en", true); !strings.Contains(got, "Type your answer!") {
		t.Fatalf("EN number no-tol script: %q", got)
	}
	if got := BuildQuestionScriptWithOptions(numNoTol, "fr", true); !strings.Contains(got, "Question ouverte chiffrée.") {
		t.Fatalf("FR number no-tol script: %q", got)
	}
	numTol := numNoTol
	numTol.Tolerance = 5
	numTol.Practice = true
	if got := BuildQuestionScriptWithOptions(numTol, "fr", true); !strings.Contains(got, "tolérance plus ou moins 5") {
		t.Fatalf("FR practice number tol script: %q", got)
	}
	if got := BuildQuestionScriptWithOptions(numTol, "en", true); !strings.Contains(got, "plus or minus 5") {
		t.Fatalf("EN practice number tol script: %q", got)
	}

	textQ := game.QuestionSnapshot{Type: sheets.QuestionTypeText, Prompt: "Capital?"}
	if got := BuildQuestionScriptWithOptions(textQ, "fr", true); !strings.Contains(got, "Écrivez votre réponse") {
		t.Fatalf("FR text script: %q", got)
	}
	if got := BuildQuestionScriptWithOptions(textQ, "en", true); !strings.Contains(got, "Open question.") {
		t.Fatalf("EN text script: %q", got)
	}

	mcq5 := game.QuestionSnapshot{
		Type:    sheets.QuestionTypeMCQ,
		Prompt:  "Pick one",
		Options: []string{"One", "Two", "Three", "Four", "Five"},
	}
	if got := BuildQuestionScriptWithOptions(mcq5, "fr", true); !strings.Contains(got, "Option 5 : Five.") {
		t.Fatalf("FR 5-option script: %q", got)
	}
	if got := BuildQuestionScriptWithOptions(mcq5, "en", false); strings.Contains(got, "Option A") {
		t.Fatalf("readOptions=false should omit options: %q", got)
	}

	// BuildRevealScript edge cases.
	if _, err := BuildRevealScript(game.QuestionSnapshot{Revealed: false}, "en"); err == nil {
		t.Fatal("expected error for unrevealed snapshot")
	}
	revText := game.QuestionSnapshot{Revealed: true, Type: sheets.QuestionTypeText, CorrectIndex: -1, CorrectAnswer: "Paris"}
	if got, err := BuildRevealScript(revText, "fr"); err != nil || !strings.Contains(got, "Paris") {
		t.Fatalf("FR reveal text = (%q, %v)", got, err)
	}
	if got, err := BuildRevealScript(revText, "en"); err != nil || !strings.Contains(got, "Paris") {
		t.Fatalf("EN reveal text = (%q, %v)", got, err)
	}
	revMCQ := game.QuestionSnapshot{Revealed: true, Type: sheets.QuestionTypeMCQ, CorrectIndex: 1, CorrectAnswer: "Blue"}
	if got, err := BuildRevealScript(revMCQ, "fr"); err != nil || !strings.Contains(got, "option B, Blue") {
		t.Fatalf("FR reveal MCQ = (%q, %v)", got, err)
	}
}

func TestOriginAuthAndErrorFormattingHelpers(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://app.example.com/ws", nil)
	req.Host = "app.example.com"
	if !isAllowedWSOrigin(req, nil) {
		t.Fatal("empty Origin should be allowed")
	}
	req.Header.Set("Origin", "ftp://app.example.com")
	if isAllowedWSOrigin(req, nil) {
		t.Fatal("non-http Origin should be rejected")
	}
	req.Header.Set("Origin", "https://sub.example.com")
	if !isAllowedWSOrigin(req, []string{"", "*.example.com"}) {
		t.Fatal("wildcard Origin pattern should match")
	}
	if isAllowedWSOrigin(req, []string{"other.example.org"}) {
		t.Fatal("non-matching Origin should be rejected")
	}

	signer, err := auth.NewSigner("voice-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("ROOM1")
	playerTok := signer.SignPlayer("ROOM1", "p1")

	rHost := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM1", nil)
	rHost.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if role, _, ok := authenticateHost(rHost, signer, "ROOM1"); !ok || role != auth.RoleHost {
		t.Fatal("expected host cookie authentication")
	}

	rQuery := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM1&token="+hostTok, nil)
	rQuery.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: "invalid"})
	if role, _, ok := authenticateHost(rQuery, signer, "ROOM1"); !ok || role != auth.RoleHost {
		t.Fatal("expected query token authentication")
	}

	rPlayer := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM1", nil)
	rPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if role, pid, ok := authenticateHost(rPlayer, signer, "ROOM1"); !ok || role != auth.RolePlayer || pid != "p1" {
		t.Fatal("expected player cookie to return RolePlayer")
	}

	rNone := httptest.NewRequest(http.MethodGet, "/ws?room=ROOM1", nil)
	if _, _, ok := authenticateHost(rNone, signer, "ROOM1"); ok {
		t.Fatal("expected unauthenticated request to fail")
	}

	// sanitizeClientVoiceError
	if got := sanitizeClientVoiceError(nil); got != "" {
		t.Fatalf("sanitizeClientVoiceError(nil) = %q", got)
	}
	safeErr := errors.New("gemini live error (400): bad prompt")
	if got := sanitizeClientVoiceError(safeErr); got != safeErr.Error() {
		t.Fatalf("sanitizeClientVoiceError(safe) = %q", got)
	}
	leakyErr := errors.New("gemini live error: bad api key leaked")
	if got := sanitizeClientVoiceError(leakyErr); got != "voice service temporarily unavailable" {
		t.Fatalf("sanitizeClientVoiceError(leaky) = %q", got)
	}

	// formatGeminiError
	if got := formatGeminiError(&geminiErrorPayload{Code: 403, Message: "denied"}).Error(); got != "gemini live error (403): denied" {
		t.Fatalf("formatGeminiError code+msg = %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{Status: "UNAVAILABLE"}).Error(); got != "gemini live error: UNAVAILABLE" {
		t.Fatalf("formatGeminiError status = %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{}).Error(); got != "gemini live error: unknown upstream error" {
		t.Fatalf("formatGeminiError empty = %q", got)
	}
}

func TestUpstreamBridgeStopFramesAndErrors(t *testing.T) {
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 1)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "k", Model: "m", Voice: "Puck", Endpoint: "ws://127.0.0.1:0"}, ctrlCh, audioCh, writerDone)

	// Unmarshalable JSON is safely ignored.
	b.sendJSON(make(chan int))
	b.sendControlJSON(make(chan int))

	// audioCh full drops frame without blocking.
	b.sendBinary([]byte{1, 2})
	b.sendBinary([]byte{3, 4})

	// Stop sends INTERRUPTED and clears resumeHandle.
	b.resumeHandle = "h1"
	b.Stop()
	if b.resumeHandle != "" {
		t.Fatal("expected Stop to clear resumeHandle")
	}
	select {
	case f := <-ctrlCh:
		if !strings.Contains(string(f.data), `"INTERRUPTED"`) {
			t.Fatalf("expected INTERRUPTED frame, got %s", string(f.data))
		}
	default:
		t.Fatal("expected INTERRUPTED frame in ctrlCh")
	}

	// Speak with canceled context returns context.Canceled.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Speak(canceledCtx, "en", "Puck", "hello", 0, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Close then verify Speak / sendAudioFrame / sendControlFrame no-op cleanly.
	b.Close()
	if err := b.Speak(context.Background(), "en", "Puck", "hello", 0, 1); err == nil {
		t.Fatal("expected error calling Speak on closed bridge")
	}
	b.sendAudioFrame(outFrame{msgType: websocket.MessageBinary, data: []byte{1, 2}})
	b.sendControlFrame(outFrame{msgType: websocket.MessageText, data: []byte("{}")})
}

func TestReadUpstreamLoopAllEventsAndDialNonJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		// Read setup message.
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		// Send non-JSON frame (ignored) followed by setupComplete.
		_ = c.Write(r.Context(), websocket.MessageText, []byte("not-json"))
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		// Read turn message.
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		// Send non-JSON, error, resumption update, goAway, odd PCM chunks, transcript, interrupted, turnComplete.
		odd1 := base64.StdEncoding.EncodeToString([]byte{1, 2, 3})
		odd2 := base64.StdEncoding.EncodeToString([]byte{4})
		msgs := []string{
			`not-json`,
			`{"error":{"code":500,"message":"boom"}}`,
			`{"sessionResumptionUpdate":{"newHandle":"rh-1"}}`,
			`{"goAway":{"timeLeft":"5s"}}`,
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + odd1 + `"}}]},"outputTranscription":{"text":"hi"}}}`,
			`{"serverContent":{"modelTurn":{"parts":[{"inlineData":{"data":"` + odd2 + `"}}]},"turnComplete":true}}`,
			`{"serverContent":{"interrupted":true}}`,
		}
		for _, m := range msgs {
			_ = c.Write(r.Context(), websocket.MessageText, []byte(m))
		}
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{
		APIKey:              "k",
		Model:               "models/test",
		Voice:               "Puck",
		Endpoint:            wsURL,
		IdleUpstreamTimeout: 5 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	if err := b.Speak(context.Background(), "en", "Puck", "hello", 0, 7); err != nil {
		t.Fatalf("Speak failed: %v", err)
	}
	b.wg.Wait()

	var ctrlMsgs []string
	for len(ctrlCh) > 0 {
		ctrlMsgs = append(ctrlMsgs, string((<-ctrlCh).data))
	}
	joinedCtrl := strings.Join(ctrlMsgs, "\n")
	for _, want := range []string{`"ERROR"`, `"reconnecting"`, `"INTERRUPTED"`, `"TURN_COMPLETE"`, `"idle"`} {
		if !strings.Contains(joinedCtrl, want) {
			t.Fatalf("missing %s in control frames: %s", want, joinedCtrl)
		}
	}

	var gotPCM []byte
	var gotTranscript bool
	for len(audioCh) > 0 {
		f := <-audioCh
		if f.msgType == websocket.MessageBinary {
			gotPCM = append(gotPCM, f.data...)
		} else if strings.Contains(string(f.data), `"TRANSCRIPT"`) {
			gotTranscript = true
		}
	}
	if len(gotPCM) != 4 || !gotTranscript {
		t.Fatalf("unexpected audio frames: pcm=%v transcript=%v", gotPCM, gotTranscript)
	}
	if b.resumeHandle != "rh-1" {
		t.Fatalf("resumeHandle = %q, want rh-1", b.resumeHandle)
	}
}

func TestHandleWSPingStopInvalidCommandsAndErrors(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("ws-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	svc := NewService(Config{
		APIKey:       "test-key",
		TurnBurst:    1,
		TurnInterval: time.Hour,
	})
	defer svc.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", svc.HandleWS(hub, signer))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Unauthenticated -> 401.
	resp, err := http.Get(srv.URL + "/ws?room=" + room.Code)
	if err != nil {
		t.Fatalf("GET /ws: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", resp.StatusCode)
	}

	// Missing room -> 404.
	resp, err = http.Get(srv.URL + "/ws?room=NOPE")
	if err != nil {
		t.Fatalf("GET /ws missing: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing room status = %d, want 404", resp.StatusCode)
	}

	// Player role -> 403.
	playerTok := signer.SignPlayer(room.Code, "p1")
	resp, err = http.Get(srv.URL + "/ws?room=" + room.Code + "&token=" + playerTok)
	if err != nil {
		t.Fatalf("GET /ws player: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("player role status = %d, want 403", resp.StatusCode)
	}

	// Disabled service -> 503.
	disabledSvc := NewService(Config{})
	defer disabledSvc.Close()
	hostTok := signer.SignHost(room.Code)
	dRec := httptest.NewRecorder()
	disabledSvc.HandleWS(hub, signer).ServeHTTP(dRec, httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&token="+hostTok, nil))
	if dRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled service status = %d, want 503", dRec.Code)
	}

	// Live WS commands: malformed JSON, PING -> PONG, STOP -> INTERRUPTED, invalid question index -> ERROR, unrevealed reveal -> ERROR.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + room.Code + "&token=" + hostTok
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Dial /ws: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	readJSONType := func() string {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read ws: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("unmarshal %s: %v", raw, err)
		}
		typ, _ := m["type"].(string)
		return typ
	}

	if got := readJSONType(); got != "STATUS" {
		t.Fatalf("first frame = %q, want STATUS", got)
	}

	_ = conn.Write(ctx, websocket.MessageText, []byte("{malformed"))
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PING"}`))
	if got := readJSONType(); got != "PONG" {
		t.Fatalf("after PING = %q, want PONG", got)
	}

	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"STOP"}`))
	if got := readJSONType(); got != "INTERRUPTED" {
		t.Fatalf("after STOP = %q, want INTERRUPTED", got)
	}

	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"SPEAK_QUESTION","question_index":999}`))
	if got := readJSONType(); got != "ERROR" {
		t.Fatalf("after bad index = %q, want ERROR", got)
	}

	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"SPEAK_REVEAL","question_index":0}`))
	if got := readJSONType(); got != "ERROR" {
		t.Fatalf("after unrevealed reveal = %q, want ERROR", got)
	}
}
