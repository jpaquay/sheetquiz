package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r278ClientConn(id string, isHost bool) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 64),
	}
}

func r278StoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	return t
}

func r278QuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r278",
		Title:          "R278 Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1",
				Options:      []string{"X", "Y"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
		},
	}
}

func TestGameHardenR278HubCodeGenRetriesEvictionAndLookupBounds(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 4)
	defer h.Close()

	// Padded lowercase valid code is normalized.
	h.codeGen = func(int) (string, error) { return "  ab23cd  ", nil }
	r1, err := h.CreateRoom(r278QuizSpec())
	if err != nil || r1.Code != "AB23CD" {
		t.Fatalf("expected normalized AB23CD, got r=%v err=%v", r1, err)
	}

	// Ambiguous or wrong-length codes rejected.
	for _, bad := range []string{"AB01IL", "ABC23", "ABCDEFG"} {
		h.codeGen = func(int) (string, error) { return bad, nil }
		if _, err := h.CreateRoom(r278QuizSpec()); err == nil {
			t.Errorf("expected invalid generated code %q rejected", bad)
		}
	}

	// Collide MaxRoomCodeRetries-1 times, then succeed on final retry.
	var attempt int
	h.codeGen = func(int) (string, error) {
		attempt++
		if attempt < MaxRoomCodeRetries {
			return "AB23CD", nil
		}
		return "EF45GH", nil
	}
	r2, err := h.CreateRoom(r278QuizSpec())
	if err != nil || r2.Code != "EF45GH" || attempt != MaxRoomCodeRetries {
		t.Fatalf("expected final-retry success EF45GH, got r=%v err=%v attempts=%d", r2, err, attempt)
	}

	// Collide all MaxRoomCodeRetries times -> ErrRoomCodeExhausted.
	h.codeGen = func(int) (string, error) { return "AB23CD", nil }
	if _, err := h.CreateRoom(r278QuizSpec()); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Fatalf("expected ErrRoomCodeExhausted, got %v", err)
	}

	// codeGen error mid-retry propagates immediately.
	genErr := errors.New("r278 codegen failure")
	attempt = 0
	h.codeGen = func(int) (string, error) {
		attempt++
		if attempt == 2 {
			return "", genErr
		}
		return "AB23CD", nil
	}
	if _, err := h.CreateRoom(r278QuizSpec()); !errors.Is(err, genErr) || attempt != 2 {
		t.Fatalf("expected genErr on attempt 2, got err=%v attempts=%d", err, attempt)
	}

	// nil codeGen falls back to generateRoomCode.
	h.codeGen = nil
	r3, err := h.CreateRoom(r278QuizSpec())
	if err != nil || !IsValidRoomCode(r3.Code) {
		t.Fatalf("expected fallback valid code, got r=%v err=%v", r3, err)
	}

	// GetRoom lookup bounds (exact maxLookupRoomCodeLen vs +1, case/space, punctuation/non-ASCII).
	if got, ok := h.GetRoom("  ab23cd "); !ok || got != r1 {
		t.Fatalf("expected case/space GetRoom hit")
	}
	if _, ok := h.GetRoom(strings.Repeat("A", maxLookupRoomCodeLen)); ok {
		t.Fatal("expected unknown 32-char code miss without rejecting")
	}
	for _, bad := range []string{"", "AB-23C", "AB23Cé", strings.Repeat("A", maxLookupRoomCodeLen+1)} {
		if _, ok := h.GetRoom(bad); ok {
			t.Errorf("expected GetRoom(%q) false", bad)
		}
	}

	// Auto-eviction of abandoned empty room when Hub is at maxRooms.
	hSmall := NewHubWithMaxRooms(time.Minute, time.Hour, 1)
	defer hSmall.Close()
	oldRoom, err := hSmall.CreateRoom(r278QuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom oldRoom: %v", err)
	}
	oldRoom.lastActivityUnixNano.Store(time.Now().UTC().Add(-2 * time.Minute).UnixNano())
	newRoom, err := hSmall.CreateRoom(r278QuizSpec())
	if err != nil || newRoom == nil {
		t.Fatalf("expected expired empty room evicted on CreateRoom, got err=%v", err)
	}
	if _, ok := hSmall.GetRoom(oldRoom.Code); ok {
		t.Fatal("expected old evicted room absent from hub")
	}
}

func TestGameHardenR278WebhookGuardsSendInboundAndClampAnswer(t *testing.T) {
	r := NewRoom("R278WB", r278QuizSpec())

	// Whitespace-only webhook URL returns immediately without creating a client.
	r.postWebhookSummary("   \t  ", "R278WB", "R278 Quiz", nil)

	// Invalid control character in URL fails NewRequestWithContext cleanly without invoking transport.
	r.postWebhookSummaryWithClient(nil, "https://example.invalid/hook", "R278WB", "R278 Quiz", nil)
	r.postWebhookSummaryWithClient(&http.Client{}, "https://example.invalid/\x7fhook", "R278WB", "R278 Quiz", nil)

	// Unstarted room: full hostInboundCh returns false without blocking.
	for range cap(r.hostInboundCh) {
		if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
			t.Fatal("expected unstarted hostInboundCh enqueue to succeed")
		}
	}
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected full unstarted hostInboundCh to return false")
	}
	// Drain hostInboundCh so we can test started blocking + Stop unblock.
	for len(r.hostInboundCh) > 0 {
		<-r.hostInboundCh
	}

	// Player inbound buffer full returns false.
	for range cap(r.playerInboundCh) {
		if !r.SendInbound(InboundMsg{Type: "PLAYER_ANSWER"}) {
			t.Fatal("expected playerInboundCh enqueue to succeed")
		}
	}
	if r.SendInbound(InboundMsg{Type: "PLAYER_ANSWER"}) {
		t.Fatal("expected full playerInboundCh to return false")
	}
	for len(r.playerInboundCh) > 0 {
		<-r.playerInboundCh
	}

	// Started room: blocked host SendInbound unblocks and returns false when doneCh closes.
	rStarted := NewRoom("R278HI", r278QuizSpec())
	rStarted.started.Store(true)
	rStarted.cancel = func() {}
	for range cap(rStarted.hostInboundCh) {
		rStarted.hostInboundCh <- InboundMsg{IsHost: true, Type: "HOST_LOCK"}
	}
	done := make(chan bool, 1)
	go func() {
		done <- rStarted.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
	}()
	time.Sleep(10 * time.Millisecond)
	close(rStarted.doneCh)
	if ok := <-done; ok {
		t.Fatal("expected blocked host SendInbound to return false on room close")
	}

	// clampAnswerText: leading whitespace/invalid UTF-8/Cf stripped before 120-rune cap.
	input := "\t\n  \xff\u200b" + strings.Repeat("a", 60) + "\n\r\t\u2028\u2029" + strings.Repeat("b", 65) + "\u200b  "
	got := clampAnswerText(input)
	if utf8.RuneCountInString(got) > maxAnswerTextRunes {
		t.Fatalf("expected clamped <= %d runes, got %d", maxAnswerTextRunes, utf8.RuneCountInString(got))
	}
	if !strings.HasPrefix(got, strings.Repeat("a", 60)+"     ") {
		t.Fatalf("expected interior line/para separators folded to spaces, got %q", got[:70])
	}
}

func TestGameHardenR278ReopenOverrideActiveStreakAndPauseExtend(t *testing.T) {
	// Reopen Q0 after Q0 & Q1 revealed -> CompletedOrder becomes [1, 0].
	// Player answers reopened Q0 while active, then host overrides Q1 to incorrect ->
	// pending Q0 streak points must adjust down immediately before Q0 reveal.
	r := NewRoom("R278RO", r278QuizSpec())
	timer := r278StoppedTimer()
	defer stopTimer(timer)

	p, err := r.handleJoin("Player One")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	pc := r278ClientConn(p.ID, false)
	r.handleRegister(pc)
	hc := r278ClientConn("host", true)
	r.handleRegister(hc)

	// Start and reveal Q0 (correct) and Q1 (correct).
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // leaderboard
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // Q1 active
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	if r.Phase != PhaseQuestionReveal || len(r.CompletedOrder) != 2 {
		t.Fatalf("expected Q1 revealed with CompletedOrder len 2, got phase=%s order=%v", r.Phase, r.CompletedOrder)
	}

	// Reopen Q0 -> order [1]; add second player so P1 answering Q0 does not auto-reveal.
	p2, _ := r.handleJoin("Player Two")
	r.handleRegister(r278ClientConn(p2.ID, false))
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)
	if r.Phase != PhaseQuestionActive || len(r.CompletedOrder) != 1 || r.CompletedOrder[0] != 1 {
		t.Fatalf("expected CompletedOrder=[1] after reopen, got phase=%s order=%v", r.Phase, r.CompletedOrder)
	}
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	beforePts := r.Players[p.ID].Answers[0].Points
	if beforePts <= 1000 {
		t.Fatalf("expected streak-2 bonus points (>1000) for pending Q0, got %d", beforePts)
	}

	// Override revealed Q1 to incorrect -> pending Q0 drops to streak 1 (<=1000).
	falseVal := false
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: p.PublicID, Correct: &falseVal}, timer)
	if r.Players[p.ID].Answers[1].Points != 0 {
		t.Fatalf("expected overridden Q1 points 0, got %d", r.Players[p.ID].Answers[1].Points)
	}
	afterPts := r.Players[p.ID].Answers[0].Points
	if afterPts >= beforePts || afterPts > 1000 {
		t.Fatalf("expected pending Q0 points adjusted down after Q1 override: before=%d after=%d", beforePts, afterPts)
	}

	// HOST_GOTO revealed Q1 clears reading state and jumps straight to PhaseQuestionReveal.
	r.WaitForRead = true
	r.Reading = true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
	if r.Phase != PhaseQuestionReveal || r.Reading {
		t.Fatalf("expected revealed HOST_GOTO -> PhaseQuestionReveal without reading, got phase=%s reading=%v", r.Phase, r.Reading)
	}

	// HOST_NEXT from PhaseLobby when all questions are revealed transitions to Q0 reveal.
	r.WaitForRead = false
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // reveal Q0
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionReveal || r.QIndex != 0 {
		t.Fatalf("expected lobby HOST_NEXT with all revealed -> Q0 reveal, got phase=%s q=%d", r.Phase, r.QIndex)
	}

	// HOST_PAUSE ignored while Reading; pause + extend capped at maxQuestionRemaining; resume shifts QStart.
	r.WaitForRead = true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 0}, timer)
	if !r.Reading {
		t.Fatal("expected Reading=true when WaitForRead enabled")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("expected HOST_PAUSE ignored during Reading")
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("expected readingDuration capped at %v, got %v", maxQuestionRemaining, r.readingDuration)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER"}, timer)
	origStart := r.QStart
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	time.Sleep(15 * time.Millisecond)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.QStart.After(origStart) {
		t.Fatalf("expected QStart shifted forward on resume: orig=%v now=%v", origStart, r.QStart)
	}

	// Pausing with zero remaining time and resuming immediately reveals.
	r.Paused = true
	r.pausedRemaining = 0
	r.pausedAt = time.Now().UTC()
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected resume with 0 remaining -> reveal, got %s", r.Phase)
	}

	// IsOpenAnswerCorrect wildcard, diacritics/ligatures, Cf stripping, and numeric overflow.
	wildcard := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"  *  "}}
	if IsOpenAnswerCorrect(wildcard, "!!!") {
		t.Fatal("expected punctuation-only rejected even for wildcard")
	}
	if !IsOpenAnswerCorrect(wildcard, "hello") {
		t.Fatal("expected alphanumeric accepted for wildcard")
	}
	textQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"cœur", "æther", "Straße", "cafe"}}
	for _, in := range []string{"COEUR", "aether", "STRASSE", "cafe\u0301", "ca\u200bfe"} {
		if !IsOpenAnswerCorrect(textQ, in) {
			t.Errorf("expected %q accepted", in)
		}
	}
	numQ := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"-1e308"}, Tolerance: math.NaN()}
	if IsOpenAnswerCorrect(numQ, "1e308") {
		t.Fatal("expected numeric overflow difference rejected")
	}
	numInf := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.Inf(1)}
	if IsOpenAnswerCorrect(numInf, "11") {
		t.Fatal("expected +Inf tolerance normalized to 0")
	}
}

func TestGameHardenR278ConcurrentHubRoomWebhookAndStatsRace(t *testing.T) {
	h := NewHubWithMaxRooms(time.Minute, time.Hour, 16)
	defer h.Close()

	r, err := h.CreateRoom(r278QuizSpec())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	var joins atomic.Int32
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				ctx := context.Background()
				_, _ = h.GetRoom(r.Code)
				_ = h.SweepExpired()
				if i%4 == 0 {
					if _, _, err := r.JoinOrReclaimPlayer(ctx, fmt.Sprintf("Player %d-%d", id, i), ""); err == nil {
						joins.Add(1)
					}
				}
				_, _ = r.Info(ctx)
				_, _ = r.Standings(ctx)
				_, _ = r.QuestionSnapshot(ctx, i%2)
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
				enabled := i%2 == 0
				_ = r.ConfigureRoom(ctx, &enabled, nil, "en")
				_ = IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"café"}}, "cafe\u0301")
			}
		}(g)
	}
	wg.Wait()
	info, err := r.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.PlayerCount != int(joins.Load()) {
		t.Fatalf("player count mismatch: info=%d joins=%d", info.PlayerCount, joins.Load())
	}
	var snap r278PayloadCheck
	raw, _ := json.Marshal(info)
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatalf("unmarshal info: %v", err)
	}
	if snap.RoomCode != r.Code {
		t.Fatalf("room code mismatch: got %q want %q", snap.RoomCode, r.Code)
	}
}

type r278PayloadCheck struct {
	RoomCode string `json:"room_code"`
}
