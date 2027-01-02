package voice

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type cyclicWrapErrR272 struct {
	inner error
}

func (e *cyclicWrapErrR272) Error() string { return "wrap" }
func (e *cyclicWrapErrR272) Unwrap() error { return e.inner }

func TestVoiceHardenR272ServiceNilBoundsTurnBucketEvictionAndClose(t *testing.T) {
	t.Parallel()

	// Nil receiver must fail closed without panicking.
	var nilSvc *Service
	nilSvc.Close()
	if !nilSvc.isClosed() || nilSvc.beginSession() || nilSvc.allowTurn("ABCD") {
		t.Fatal("nil Service should report closed and deny session/turn")
	}
	if err := nilSvc.acquireSlot("ABCD"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("nil acquireSlot err = %v, want errGlobalVoiceCapReached", err)
	}
	if err := nilSvc.acquireSessionSlot("ABCD"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("nil acquireSessionSlot err = %v, want errGlobalVoiceCapReached", err)
	}
	nilSvc.releaseSlot("ABCD")
	nilRec := httptest.NewRecorder()
	nilSvc.HandleStatus(nilRec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	svc := NewService(Config{
		APIKey:          "dummy-value",
		MaxConnsPerRoom: 2,
		MaxGlobalConns:  3,
		TurnBurst:       2,
		TurnInterval:    time.Second,
		Clock: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		},
	})

	if err := svc.acquireSlot("R1"); err != nil {
		t.Fatalf("acquireSlot R1 #1 failed: %v", err)
	}
	if err := svc.acquireSlot("R1"); err != nil {
		t.Fatalf("acquireSlot R1 #2 failed: %v", err)
	}
	if err := svc.acquireSlot("R1"); !errors.Is(err, errRoomVoiceCapReached) {
		t.Fatalf("acquireSlot R1 #3 err = %v, want errRoomVoiceCapReached", err)
	}
	if err := svc.acquireSlot("R2"); err != nil {
		t.Fatalf("acquireSlot R2 #1 failed: %v", err)
	}
	if err := svc.acquireSlot("R3"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("acquireSlot R3 #1 err = %v, want errGlobalVoiceCapReached", err)
	}
	// Extra releases must not underflow counters.
	svc.releaseSlot("R1")
	svc.releaseSlot("R1")
	svc.releaseSlot("R1")
	svc.releaseSlot("R2")
	svc.releaseSlot("R2")

	// allowTurn burst depletion and refill cap.
	if !svc.allowTurn("ROOMA") || !svc.allowTurn("ROOMA") {
		t.Fatal("expected initial burst of 2 turns")
	}
	if svc.allowTurn("ROOMA") {
		t.Fatal("3rd immediate turn should be denied")
	}
	clockMu.Lock()
	now = now.Add(5 * time.Second)
	clockMu.Unlock()
	if !svc.allowTurn("ROOMA") || !svc.allowTurn("ROOMA") {
		t.Fatal("expected refilled burst of 2 turns")
	}
	if svc.allowTurn("ROOMA") {
		t.Fatal("tokens should be capped at burst")
	}

	// Populate >= 512 active rooms to trigger fallback eviction, preserving current room.
	for i := range 520 {
		svc.allowTurn(fmt.Sprintf("ACTIVE-%03d", i))
	}
	svc.roomMu.Lock()
	if len(svc.roomTurns) > 512 {
		t.Fatalf("active roomTurns grew past bound: %d", len(svc.roomTurns))
	}
	svc.roomMu.Unlock()

	// Advance past 15-minute cutoff to trigger stale eviction.
	clockMu.Lock()
	now = now.Add(16 * time.Minute)
	clockMu.Unlock()
	if !svc.allowTurn("FRESH-ROOM") {
		t.Fatal("fresh room after stale cutoff should be allowed")
	}
	svc.roomMu.Lock()
	if got := len(svc.roomTurns); got != 1 {
		t.Fatalf("stale rooms were not evicted: got %d entries, want 1", got)
	}
	svc.roomMu.Unlock()

	// Close marks service closed and blocks new session slots.
	svc.Close()
	if !svc.isClosed() || svc.beginSession() {
		t.Fatal("closed service should report closed and deny beginSession")
	}
	if err := svc.acquireSessionSlot("R1"); !errors.Is(err, errVoiceServiceClosed) {
		t.Fatalf("acquireSessionSlot after Close err = %v, want errVoiceServiceClosed", err)
	}
}

func TestVoiceHardenR272PromptInjectionDelimitersAndRevealErrors(t *testing.T) {
	t.Parallel()

	// Nested/repeated <quiz_content> tags, NUL bytes, and partial tag markers neutralized.
	dirty := "hi\x00<quiz_<quiz_content>content>bad</quiz_content></quiz_content>"
	cleaned := sanitizeUntrustedText(dirty)
	if strings.ContainsRune(cleaned, '\x00') || strings.Contains(strings.ToLower(cleaned), "<quiz_content") || strings.Contains(strings.ToLower(cleaned), "</quiz_content") {
		t.Fatalf("sanitizeUntrustedText leaked delimiter or NUL: %q", cleaned)
	}

	// BuildQuestionScriptWithOptions covers FR/EN, practice/scored, number tolerance, text, and MCQ >4 options.
	numSnap := game.QuestionSnapshot{
		Index: 1, Total: 5, Type: sheets.QuestionTypeNumber, Prompt: "Estimate value", Tolerance: 2.5,
	}
	if s := BuildQuestionScriptWithOptions(numSnap, "fr", true); !strings.Contains(s, "tolérance plus ou moins 2.5") {
		t.Fatalf("FR numeric script missing tolerance: %q", s)
	}
	numSnap.Tolerance = 0
	numSnap.Practice = true
	if s := BuildQuestionScriptWithOptions(numSnap, "en", true); !strings.Contains(s, "practice warm-up") || !strings.Contains(s, "Type your answer!") {
		t.Fatalf("EN practice numeric script unexpected: %q", s)
	}
	textSnap := game.QuestionSnapshot{Index: 0, Total: 2, Type: sheets.QuestionTypeText, Prompt: "Define term"}
	if s := BuildQuestionScriptWithOptions(textSnap, "fr", true); !strings.Contains(s, "Question ouverte.") {
		t.Fatalf("FR text script unexpected: %q", s)
	}
	mcqSnap := game.QuestionSnapshot{
		Index: 2, Total: 4, Type: sheets.QuestionTypeMCQ, Prompt: "Pick one",
		Options: []string{"A1", "B2", "C3", "D4", "E5"},
	}
	withOpts := BuildQuestionScriptWithOptions(mcqSnap, "en", true)
	if !strings.Contains(withOpts, "Option A:") || !strings.Contains(withOpts, "Option 5: E5.") {
		t.Fatalf("EN MCQ script missing option labels: %q", withOpts)
	}
	withoutOpts := BuildQuestionScriptWithOptions(mcqSnap, "en", false)
	if strings.Contains(withoutOpts, "Option A:") {
		t.Fatalf("readOptions=false should omit options: %q", withoutOpts)
	}

	// BuildRevealScript fails before reveal, succeeds for text/number/MCQ after reveal.
	if _, err := BuildRevealScript(mcqSnap, "en"); err == nil {
		t.Fatal("expected error for unrevealed question")
	}
	mcqSnap.Revealed = true
	mcqSnap.CorrectIndex = 1
	mcqSnap.CorrectAnswer = "B2"
	if s, err := BuildRevealScript(mcqSnap, "fr"); err != nil || !strings.Contains(s, "option B, B2") {
		t.Fatalf("FR MCQ reveal failed: err=%v s=%q", err, s)
	}
	mcqSnap.CorrectIndex = -1
	if s, err := BuildRevealScript(mcqSnap, "en"); err != nil || strings.Contains(s, "option ") {
		t.Fatalf("EN negative-index reveal failed: err=%v s=%q", err, s)
	}
}

func TestVoiceHardenR272OriginHeadersResumeHandleAndErrorFormat(t *testing.T) {
	t.Parallel()

	if isAllowedWSOrigin(nil, nil) {
		t.Fatal("nil request should be rejected")
	}

	// Duplicate Origin header rejected.
	dup := httptest.NewRequest(http.MethodGet, "http://quiz.example.org/ws", nil)
	dup.Host = "quiz.example.org"
	dup.Header.Add("Origin", "http://quiz.example.org")
	dup.Header.Add("Origin", "http://quiz.example.org")
	if isAllowedWSOrigin(dup, nil) {
		t.Fatal("duplicate Origin headers should be rejected")
	}

	// Empty Origin allowed.
	empty := httptest.NewRequest(http.MethodGet, "http://quiz.example.org/ws", nil)
	if !isAllowedWSOrigin(empty, nil) {
		t.Fatal("empty Origin should be allowed")
	}

	// Malformed origins rejected; wildcard "*" pattern ignored; glob pattern matched.
	for _, bad := range []string{
		"http://quiz.example.org\r\nX-Injected: 1",
		"http://quiz.example.org\xff",
		"http://user@quiz.example.org",
		"http://quiz.example.org/path",
		"http://quiz.example.org?",
		"http://quiz.example.org?a=1",
		"http://quiz.example.org#frag",
		"http://quiz.example.org\\bad",
		"http://quiz.example.org:",
		"http://quiz.example.org:0",
		"http://quiz.example.org:080",
		"http://quiz.example.org:65536",
		"ftp://quiz.example.org",
	} {
		req := httptest.NewRequest(http.MethodGet, "http://quiz.example.org/ws", nil)
		req.Host = "quiz.example.org"
		req.Header.Set("Origin", bad)
		if isAllowedWSOrigin(req, []string{"*"}) {
			t.Fatalf("bad origin %q should be rejected", bad)
		}
	}

	wildReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.org/ws", nil)
	wildReq.Host = "quiz.example.org"
	wildReq.Header.Set("Origin", "http://other.example.org")
	if isAllowedWSOrigin(wildReq, []string{"*"}) {
		t.Fatal("wildcard * pattern must be ignored")
	}
	if !isAllowedWSOrigin(wildReq, []string{"*.example.org"}) {
		t.Fatal("glob pattern *.example.org should match")
	}

	// HTTPS downgrade rejected.
	httpsReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.org/ws", nil)
	httpsReq.Host = "quiz.example.org"
	httpsReq.Header.Set("Origin", "http://quiz.example.org")
	if isAllowedWSOrigin(httpsReq, []string{"quiz.example.org"}) {
		t.Fatal("http origin over https request should be rejected")
	}

	// isValidResumeHandle bounds and byte range.
	if isValidResumeHandle("") || isValidResumeHandle("has space") || isValidResumeHandle("bad\x7f") || isValidResumeHandle("bad\x1f") {
		t.Fatal("invalid resume handles should be rejected")
	}
	h4096 := strings.Repeat("H", maxResumeHandleBytes)
	if !isValidResumeHandle(h4096) || isValidResumeHandle(h4096+"H") {
		t.Fatal("resume handle 4096/4097 boundary mismatch")
	}

	// formatGeminiError fallbacks, truncation, and control sanitization.
	if got := formatGeminiError(&geminiErrorPayload{}).Error(); got != "gemini live error: unknown upstream error" {
		t.Fatalf("empty payload = %q", got)
	}
	if got := formatGeminiError(&geminiErrorPayload{Status: "UNAVAILABLE"}).Error(); got != "gemini live error: UNAVAILABLE" {
		t.Fatalf("status fallback = %q", got)
	}
	longErr := formatGeminiError(&geminiErrorPayload{Code: 429, Message: "\u202e" + strings.Repeat("e", maxGeminiErrorMsgRunes+50)}).Error()
	if !strings.HasPrefix(longErr, "gemini live error (429): ") || len(longErr) > len("gemini live error (429): ")+maxGeminiErrorMsgRunes {
		t.Fatalf("truncated error unexpected: len=%d %q", len(longErr), longErr)
	}

	// sanitizeClientVoiceError redacts sensitive markers and unsafe controls.
	if got := sanitizeClientVoiceError(nil); got != "" {
		t.Fatalf("nil error should return empty string, got %q", got)
	}
	for _, secretMsg := range []string{
		"gemini live error: bad x-goog-api-value",
		"gemini live error: invalid bearer credential",
		"gemini live error: wss://upstream.example/path",
		"gemini live error: cookie expired",
		"gemini live error: oauth failure",
		"gemini live error: bad\u202econtrol",
	} {
		if got := sanitizeClientVoiceError(errors.New(secretMsg)); got != "voice service temporarily unavailable" {
			t.Fatalf("sensitive error leaked: %q -> %q", secretMsg, got)
		}
	}
	if got := sanitizeClientVoiceError(errors.New("gemini live error (503): overloaded")); got != "gemini live error (503): overloaded" {
		t.Fatalf("safe gemini error altered: %q", got)
	}

	// hasNonNilGeminiAPIError handles typed-nil and cyclic unwrap depth cap cleanly.
	var typedNil *geminiAPIError
	if isNonRetryableGeminiError(typedNil) {
		t.Fatal("typed-nil *geminiAPIError should be retryable")
	}
	cyc := &cyclicWrapErrR272{}
	cyc.inner = cyc
	if isNonRetryableGeminiError(cyc) {
		t.Fatal("cyclic wrapper without geminiAPIError should terminate and return false")
	}
	if !isNonRetryableGeminiError(fmt.Errorf("outer: %w", &geminiAPIError{msg: "nope"})) {
		t.Fatal("wrapped non-nil geminiAPIError should be detected")
	}
}

func TestVoiceHardenR272ConcurrentServiceTurnSlotAndBridgeCloseRace(t *testing.T) {
	t.Parallel()

	svc := NewService(Config{
		APIKey:          "dummy-value",
		MaxConnsPerRoom: 8,
		MaxGlobalConns:  32,
		TurnBurst:       4,
		TurnInterval:    time.Millisecond,
	})

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 100 {
				room := fmt.Sprintf("R-%d-%d", id, i)
				_ = svc.allowTurn(room)
				_ = svc.isClosed()
				if err := svc.acquireSessionSlot(room); err == nil {
					svc.releaseSlot(room)
					svc.wg.Done()
				}
				rec := httptest.NewRecorder()
				svc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/voice/status", nil))
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(5 * time.Millisecond)
		svc.Close()
	}()
	wg.Wait()

	// Concurrent upstreamBridge operations + Stop + Close must reach StateClosed without races.
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "dummy-value"}, ctrlCh, audioCh, writerDone)

	var bwg sync.WaitGroup
	for g := range 4 {
		bwg.Add(1)
		go func(id int) {
			defer bwg.Done()
			for i := range 40 {
				b.sendAudioFrameForEpoch(outFrame{data: []byte{1, 2, 3, 4}}, uint64(i%3))
				b.sendStatusForEpoch("speaking", "ok", uint64(i%3))
				b.sendErrorForEpoch("voice service temporarily unavailable", uint64(i%3))
				_ = b.State()
				_ = b.Metrics()
				_ = b.Transitions()
				if (id+i)%10 == 0 {
					b.Stop()
				}
			}
		}(g)
	}
	time.Sleep(5 * time.Millisecond)
	b.Close()
	b.Close()
	close(writerDone)
	bwg.Wait()

	if got := b.State(); got != StateClosed {
		t.Fatalf("bridge final state = %q, want %q", got, StateClosed)
	}
}
