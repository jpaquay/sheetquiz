package game

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r254NewClient(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

type r254RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r254RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r254Quiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:     "sheet-r254",
		Title:       "Quiz R254",
		ScoringMode: "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0?",
				Options:      []string{"A", "B", "C"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1?",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:           2,
				Type:            sheets.QuestionTypeNumber,
				Prompt:          "Q2?",
				AcceptedAnswers: []string{"\u221212,5"},
				Tolerance:       0.25,
				TimeSec:         20,
			},
		},
	}
}

func r254Drain(ch <-chan []byte) []json.RawMessage {
	var out []json.RawMessage
	for {
		select {
		case data, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, append([]byte(nil), data...))
		default:
			return out
		}
	}
}

func TestGameHardenR254ModelScoringAndUnicodeNormalization(t *testing.T) {
	// CalculateScore boundary checks.
	if got := CalculateScore("speed", -5*time.Second, 20*time.Second, 0); got != 1000 {
		t.Fatalf("speed negative elapsed streak 0 = %d, want 1000", got)
	}
	if got := CalculateScore("speed", 30*time.Second, 20*time.Second, 6); got != 1000 {
		t.Fatalf("speed overtime streak 6 = %d, want 1000 (500 + 500)", got)
	}
	if got := CalculateScore("speed", 10*time.Second, 0, 10); got != 1500 {
		t.Fatalf("speed zero duration streak 10 = %d, want 1500", got)
	}
	if got := CalculateScore("standard", 19*time.Second, 20*time.Second, 3); got != 1200 {
		t.Fatalf("standard streak 3 = %d, want 1200", got)
	}

	// applyPointsMultiplier guards.
	for _, mult := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2, 1, 1e12} {
		if got := applyPointsMultiplier(1000, mult); got != 1000 {
			t.Errorf("applyPointsMultiplier(1000, %v) = %d, want 1000", mult, got)
		}
	}
	if got := applyPointsMultiplier(1000, 1.5); got != 1500 {
		t.Fatalf("applyPointsMultiplier(1000, 1.5) = %d, want 1500", got)
	}

	// IsOpenAnswerCorrect numeric edge cases.
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"bad-entry", "\u221212,5"},
		Tolerance:       math.NaN(),
	}
	if !IsOpenAnswerCorrect(qNum, "\u221212.5") || IsOpenAnswerCorrect(qNum, "\u221212.6") {
		t.Fatal("expected NaN tolerance to clamp to 0 and match exact Unicode minus")
	}
	qNum.Tolerance = math.Inf(1)
	if !IsOpenAnswerCorrect(qNum, "-12.5") || IsOpenAnswerCorrect(qNum, "-13") {
		t.Fatal("expected +Inf tolerance to clamp to 0")
	}
	qNum.Tolerance = -5
	if !IsOpenAnswerCorrect(qNum, "-12.5") || IsOpenAnswerCorrect(qNum, "-12.51") {
		t.Fatal("expected negative tolerance to clamp to 0")
	}

	// Text normalization: NFD combining marks, ligatures, Turkish dotless i, Polish l, Nordic o, Cf chars, wildcard.
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"cœur æther straße łódź istanbul"},
	}
	if !IsOpenAnswerCorrect(qText, "CO\u200bEUR ae\u200fther STRASSE Lo\u0301dz \u0131stanbul") {
		t.Fatal("expected folded ligatures, NFD marks, dotless i, and Cf stripping to match")
	}
	qWild := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{" * "},
	}
	if !IsOpenAnswerCorrect(qWild, "anything") || IsOpenAnswerCorrect(qWild, "   ") {
		t.Fatal("expected whitespace wildcard to match non-empty text only")
	}
}

func TestGameHardenR254RoomPreStartLifecycleExtendAndOverrideEdges(t *testing.T) {
	// Pre-start channels must return false instead of blocking when full.
	preRoom := NewRoom("AB23CD", r254Quiz())
	c := r254NewClient("host-pre", true, 16)
	for i := 0; i < cap(preRoom.lifecycleCh); i++ {
		if !preRoom.Register(c) {
			t.Fatalf("Register #%d unexpectedly failed before full", i)
		}
	}
	if preRoom.Register(c) {
		t.Fatal("expected Register to return false when pre-start lifecycleCh is full")
	}
	for i := 0; i < cap(preRoom.hostInboundCh); i++ {
		if !preRoom.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
			t.Fatalf("SendInbound #%d unexpectedly failed before full", i)
		}
	}
	if preRoom.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected SendInbound(IsHost) to return false when pre-start hostInboundCh is full")
	}

	// Start/Stop cleanly closes Done() channel without leaking goroutines.
	r := NewRoom("EF45GH", r254Quiz())
	r.Start(context.Background())
	r.Stop()
	select {
	case <-r.Done():
	case <-time.After(time.Second):
		t.Fatal("expected started room to close Done() on Stop()")
	}
	if r.Register(c) || r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected Register and SendInbound to return false after Stop()")
	}

	// Controlled actor tests on a fresh room (no background goroutine needed).
	room := NewRoom("JK67MN", r254Quiz())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	hostConn := r254NewClient("host", true, 32)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: hostConn}, timer)
	p1, _, err := room.handleJoinWithCookie("Alpha", "")
	if err != nil {
		t.Fatalf("join p1: %v", err)
	}
	p2, _, err := room.handleJoinWithCookie("Beta", "")
	if err != nil {
		t.Fatalf("join p2: %v", err)
	}
	p1Conn := r254NewClient(p1.ID, false, 32)
	p2Conn := r254NewClient(p2.ID, false, 32)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: p1Conn}, timer)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: p2Conn}, timer)

	// Q0: p1 answers WRONG initially, p2 answers RIGHT.
	room.WaitForRead = true
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if !room.Reading {
		t.Fatal("expected Reading=true when WaitForRead=true")
	}
	// HOST_EXTEND_TIMER while Reading increases readingDuration and caps at maxQuestionRemaining.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	if room.readingDuration != 320*time.Second {
		t.Fatalf("readingDuration = %v, want 320s", room.readingDuration)
	}
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // ends reading
	if room.Reading {
		t.Fatal("expected Reading=false after HOST_NEXT")
	}

	// Simulate deadline already in the past; HOST_EXTEND_TIMER clamps base to now.
	room.QDeadline = time.Now().UTC().Add(-5 * time.Second)
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 15}, timer)
	if rem := time.Until(room.QDeadline); rem < 10*time.Second || rem > 16*time.Second {
		t.Fatalf("expected extended deadline ~15s from now, got %v", rem)
	}

	room.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	room.handleInbound(InboundMsg{PlayerID: p2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected PhaseQuestionReveal after both answered, got %s", room.Phase)
	}
	p1ScoreBefore := room.Players[p1.ID].Score

	// Advance to Q1 and have p1 answer RIGHT while Q1 is still active.
	room.WaitForRead = false
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard}, timer)
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	room.handleInbound(InboundMsg{PlayerID: p1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
	q1BeforeOverride := room.Players[p1.ID].Answers[1].Points

	// Override Q0 for p1 to correct=true while Q1 is active and unrevealed:
	// both Q0 score AND Q1 active streak bonus must increase.
	truth := true
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: p1.PublicID, Correct: &truth}, timer)
	if got := room.Players[p1.ID].Score; got <= p1ScoreBefore {
		t.Fatalf("expected p1 score to increase after override: before=%d after=%d", p1ScoreBefore, got)
	}
	if got := room.Players[p1.ID].Answers[1].Points; got <= q1BeforeOverride {
		t.Fatalf("expected active Q1 points to gain streak bonus: before=%d after=%d", q1BeforeOverride, got)
	}

	// Kicking p2 (who hasn't answered Q1 yet) auto-reveals Q1 because p1 already answered.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: p2.PublicID}, timer)
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected kicking last unanswered player to reveal Q1, got %s", room.Phase)
	}
	if len(r254Drain(p2Conn.SendCh)) == 0 {
		t.Fatal("expected KICKED frame enqueued to p2")
	}

	// Webhook helper edge cases (offline).
	room.postWebhookSummary("   ", room.Code, room.Quiz.Title, nil)
	room.postWebhookSummaryWithClient(nil, "https://webhook.example.test/hook", room.Code, room.Quiz.Title, nil)
	room.postWebhookSummaryWithClient(&http.Client{}, "   ", room.Code, room.Quiz.Title, nil)
	room.postWebhookSummaryWithClient(&http.Client{
		Transport: r254RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, nil
		}),
	}, "https://webhook.example.test/hook", room.Code, room.Quiz.Title, nil)
	whSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer whSrv.Close()
	room.postWebhookSummaryWithClient(whSrv.Client(), whSrv.URL, room.Code, room.Quiz.Title, room.sortedLeaderboard())
}

func TestGameHardenR254HubAndRoomConcurrentRace(t *testing.T) {
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("expected error for negative room code length")
	}

	h := NewHubWithMaxRooms(10*time.Minute, time.Hour, 4)
	defer h.Close()

	// Retry exhaustion returns ErrRoomCodeExhausted.
	quiz := r254Quiz()
	h.mu.Lock()
	h.codeGen = func(int) (string, error) { return "AB23CD", nil }
	h.mu.Unlock()
	r1, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom r1: %v", err)
	}
	if _, err := h.CreateRoom(quiz); !errors.Is(err, ErrRoomCodeExhausted) {
		t.Fatalf("CreateRoom collision exhaustion = %v, want ErrRoomCodeExhausted", err)
	}

	// Restore default codeGen and stress concurrent Hub + Room operations under -race.
	h.mu.Lock()
	h.codeGen = generateRoomCode
	h.mu.Unlock()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = h.GetRoom(r1.Code)
				_ = h.SweepExpired()
				_ = r1.LastActivity()
				_ = r1.ConnectedCount()
				ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
				_, _ = r1.QuestionSnapshot(ctx, 0)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
