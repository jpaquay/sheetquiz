package game

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r281RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r281RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r281Quiz(mode string, qs []sheets.QuestionSpec) *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r281",
		Title:          "R281 Quiz",
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    mode,
		Questions:      qs,
	}
}

func r281DrainFrames(ch <-chan []byte) []map[string]any {
	var out []map[string]any
	for {
		select {
		case raw, ok := <-ch:
			if !ok {
				return out
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err == nil {
				out = append(out, m)
			}
		default:
			return out
		}
	}
}

func r281NewClient(id string, isHost bool, buf int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, buf),
	}
}

func TestGameHardenR281RoomWebhookNilResponseAndEmptyGuards(t *testing.T) {
	r := NewRoom("R281WH", r281Quiz("speed", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
	}))

	standings := []PlayerState{
		{ID: "secret-id-1", PublicID: "p1", Name: "PlayerOne", Score: 1500, Streak: 2},
		{ID: "secret-id-2", PublicID: "p2", Name: "PlayerTwo", Score: 1000, Streak: 0},
	}

	raw, err := buildWebhookPayload("R281WH", "R281 Quiz", standings)
	if err != nil {
		t.Fatalf("buildWebhookPayload failed: %v", err)
	}
	if strings.Contains(string(raw), "secret-id-1") || strings.Contains(string(raw), "secret-id-2") {
		t.Fatalf("webhook payload leaked internal player ID: %s", string(raw))
	}
	var decoded struct {
		RoomCode  string            `json:"room_code"`
		Standings []WebhookStanding `json:"standings"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal webhook payload: %v", err)
	}
	if decoded.RoomCode != "R281WH" || len(decoded.Standings) != 2 || decoded.Standings[0].Rank != 1 || decoded.Standings[1].Rank != 2 {
		t.Fatalf("unexpected webhook payload: %+v", decoded)
	}

	// Whitespace-only URL is a safe no-op in postWebhookSummary.
	r.postWebhookSummary("   \t  ", "R281WH", "R281 Quiz", standings)

	// Empty URL and nil client return cleanly without panic.
	r.postWebhookSummaryWithClient(nil, "https://example.invalid/hook", "R281WH", "R281 Quiz", standings)
	r.postWebhookSummaryWithClient(&http.Client{}, "   ", "R281WH", "R281 Quiz", standings)

	// RoundTripper returning (nil, nil) must not panic.
	var nilRespCalls atomic.Int32
	nilRespClient := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			nilRespCalls.Add(1)
			return nil, nil
		}),
	}
	r.postWebhookSummaryWithClient(nilRespClient, "https://example.invalid/hook", "R281WH", "R281 Quiz", standings)
	if nilRespCalls.Load() != 1 {
		t.Fatalf("expected 1 nil-response call, got %d", nilRespCalls.Load())
	}

	// Non-2xx response with body larger than 64 KiB is drained safely.
	largeErrClient := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", 96<<10))),
				Header:     make(http.Header),
			}, nil
		}),
	}
	r.postWebhookSummaryWithClient(largeErrClient, "https://example.invalid/hook", "R281WH", "R281 Quiz", standings)

	// Transport error path.
	errClient := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network unreachable")
		}),
	}
	r.postWebhookSummaryWithClient(errClient, "https://example.invalid/hook", "R281WH", "R281 Quiz", standings)

	// ConfigureRoom before Start clamps practiceCount to [0, 2] and updates WaitForRead.
	wait := true
	highPractice := 9
	if err := r.ConfigureRoom(context.Background(), &wait, &highPractice, "fr"); err != nil {
		t.Fatalf("ConfigureRoom high failed: %v", err)
	}
	if !r.WaitForRead || r.PracticeCount != 2 || len(r.Quiz.Questions) != 3 {
		t.Fatalf("unexpected pre-start config: wait=%v practice=%d totalQ=%d", r.WaitForRead, r.PracticeCount, len(r.Quiz.Questions))
	}
	negPractice := -3
	waitFalse := false
	if err := r.ConfigureRoom(context.Background(), &waitFalse, &negPractice, "en"); err != nil {
		t.Fatalf("ConfigureRoom negative failed: %v", err)
	}
	if r.WaitForRead || r.PracticeCount != 0 || len(r.Quiz.Questions) != 1 {
		t.Fatalf("unexpected clamped config: wait=%v practice=%d totalQ=%d", r.WaitForRead, r.PracticeCount, len(r.Quiz.Questions))
	}

	// Practice count must be ignored once an answer exists.
	p, err := r.handleJoin("UnitA")
	if err != nil {
		t.Fatalf("handleJoin failed: %v", err)
	}
	r.Players[p.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000}
	onePractice := 1
	if err := r.ConfigureRoom(context.Background(), nil, &onePractice, "en"); err != nil {
		t.Fatalf("ConfigureRoom with answer failed: %v", err)
	}
	if r.PracticeCount != 0 || len(r.Quiz.Questions) != 1 {
		t.Fatalf("practice count changed after answer existed: practice=%d totalQ=%d", r.PracticeCount, len(r.Quiz.Questions))
	}
}

func TestGameHardenR281PodiumStatsTieBreaksPracticeStreakAndMerge(t *testing.T) {
	quiz := r281Quiz("standard", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "S0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "P1", Practice: true, Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		{Index: 2, Type: sheets.QuestionTypeMCQ, Prompt: "S2", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		{Index: 3, Type: sheets.QuestionTypeMCQ, Prompt: "S3", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
	})
	r := NewRoom("R281PD", quiz)
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	pAlpha, _ := r.handleJoin("Alpha")
	pBeta, _ := r.handleJoin("Beta")
	pGamma, _ := r.handleJoin("Gamma")

	// Mark players connected and simulate duplicate CompletedOrder entry plus practice in middle.
	r.Players[pAlpha.ID].Connected = true
	r.Players[pBeta.ID].Connected = true
	r.Players[pGamma.ID].Connected = true

	r.QuestionStatuses = []QuestionStatus{QuestionRevealed, QuestionRevealed, QuestionRevealed, QuestionActive}
	r.CompletedOrder = []int{0, 1, 0, 2} // duplicate index 0 and practice index 1

	// Alpha: correct on S0 (negative ResponseMs clamped to 0), wrong on P1 (ignored for streak!), correct on S2 (200ms).
	r.Players[pAlpha.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: -50}
	r.Players[pAlpha.ID].Answers[1] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 100}
	r.Players[pAlpha.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: true, Points: 1100, ResponseMs: 200}

	// Beta: unanswered on S0 (resets streak), correct on S2 (100ms).
	r.Players[pBeta.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 100}

	// Gamma: wrong on S0 (500ms), wrong on S2 (500ms).
	r.Players[pGamma.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 500}
	r.Players[pGamma.ID].Answers[2] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 500}

	r.recomputePlayerCompletedPoints(r.Players[pAlpha.ID])
	r.recomputeAllStats()
	if r.Players[pAlpha.ID].Streak != 2 {
		t.Fatalf("expected practice question not to break Alpha streak; got %d", r.Players[pAlpha.ID].Streak)
	}
	if r.Players[pAlpha.ID].Answers[2].Points != 1100 {
		t.Fatalf("expected deduplicated CompletedOrder points 1100 on Q2, got %d", r.Players[pAlpha.ID].Answers[2].Points)
	}
	if r.Players[pBeta.ID].Streak != 1 {
		t.Fatalf("expected Beta streak 1, got %d", r.Players[pBeta.ID].Streak)
	}

	ps := r.computePodiumStats()
	if ps.TotalQuestionsPlayed != 2 {
		t.Fatalf("expected 2 scored questions (deduped, no practice), got %d", ps.TotalQuestionsPlayed)
	}
	// Total answered = 2 (Alpha) + 1 (Beta) + 2 (Gamma) = 5; correct = 3 -> round(60%) = 60.
	if ps.AvgAccuracyPct != 60 {
		t.Fatalf("expected avg accuracy 60, got %d", ps.AvgAccuracyPct)
	}
	// Alpha avgMs = (0 + 200) / 2 = 100 (negative -50 not subtracted); ties Beta (100), Alpha has more correct (2 > 1).
	if ps.FastestPlayer == nil || ps.FastestPlayer.Name != "Alpha" || ps.FastestPlayer.AvgResponseMs != 100 {
		t.Fatalf("unexpected fastest player: %+v", ps.FastestPlayer)
	}
	if ps.LongestStreakPlayer == nil || ps.LongestStreakPlayer.Name != "Alpha" || ps.LongestStreakPlayer.Streak != 2 {
		t.Fatalf("unexpected longest streak player: %+v", ps.LongestStreakPlayer)
	}

	// Practice reveal skips PhaseLeaderboard on HOST_NEXT.
	r.Phase = PhaseQuestionReveal
	r.QIndex = 1
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionActive || r.QIndex != 3 {
		t.Fatalf("expected practice reveal HOST_NEXT to jump to Q3 active, got phase=%s q=%d", r.Phase, r.QIndex)
	}

	// Setup active Q3: Alpha wrong, Gamma correct, Beta already answered -> merge Gamma into Alpha triggers auto-reveal.
	r.QDeadline = time.Now().UTC().Add(15 * time.Second)
	r.Players[pAlpha.ID].Answers[3] = RoundAnswer{Choice: 1, Correct: false, Points: 0, ResponseMs: 300}
	r.Players[pGamma.ID].Answers[3] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 400}
	r.Players[pBeta.ID].Answers[3] = RoundAnswer{Choice: 0, Correct: true, Points: 1000, ResponseMs: 250}
	gammaConn := r281NewClient(pGamma.ID, false, 8)
	r.addClient(gammaConn)

	// Self-merge via internal ID + PublicID must be a no-op.
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: pAlpha.ID,
		TargetPlayerID: pAlpha.PublicID,
	}, timer)
	if _, ok := r.Players[pAlpha.ID]; !ok {
		t.Fatal("self-merge unexpectedly removed Alpha")
	}

	// Merge Gamma into Alpha: Alpha gets Gamma's correct Q3 answer and preserves its own faster Q0/Q2 answers.
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: pGamma.PublicID,
		TargetPlayerID: pAlpha.ID,
	}, timer)
	if _, exists := r.Players[pGamma.ID]; exists {
		t.Fatal("expected Gamma to be removed after merge")
	}
	if _, kicked := r.kickedIDs[pGamma.ID]; !kicked {
		t.Fatal("expected Gamma to be recorded in kickedIDs after merge")
	}
	if !r.Players[pAlpha.ID].Answers[3].Correct {
		t.Fatal("expected Alpha Q3 answer to be replaced with Gamma's correct answer")
	}
	if r.Players[pAlpha.ID].Answers[0].ResponseMs != -50 {
		t.Fatal("expected Alpha existing correct Q0 answer to remain intact")
	}
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected merge to trigger auto-reveal, got phase=%s", r.Phase)
	}
	frames := r281DrainFrames(gammaConn.SendCh)
	foundMerged := false
	for _, f := range frames {
		if f["type"] == "KICKED" && f["reason"] == "merged" {
			foundMerged = true
		}
	}
	if !foundMerged {
		t.Fatalf("expected KICKED reason=merged frame for Gamma, got %+v", frames)
	}
}

func TestGameHardenR281RegisterReplaceMaxClientsAndModelUnicodeEdges(t *testing.T) {
	quiz := r281Quiz("speed", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
	})
	r := NewRoom("R281RG", quiz)
	r.SetMaxPlayers(1)
	p1, err := r.handleJoin("PlayerOne")
	if err != nil {
		t.Fatalf("join p1: %v", err)
	}
	// Put room at maxClients using p1's conn quota + host quota.
	maxClients := r.maxPlayersLimit()*MaxConnsPerPlayer + MaxConnsPerHost
	r.Phase = PhaseQuestionActive
	r.QIndex = 0
	r.QDeadline = time.Now().UTC().Add(10 * time.Second)
	r.QuestionStatuses[0] = QuestionActive

	// Verify nil SendCh is safely ignored/closed without panic.
	r.handleRegister(&ClientConn{ID: p1.ID, IsHost: false, Conn: new(websocket.Conn), SendCh: nil})

	sharedConn := new(websocket.Conn)
	oldClient := &ClientConn{ID: p1.ID, IsHost: false, Conn: sharedConn, SendCh: make(chan []byte, 4)}
	r.handleRegister(oldClient)
	if !r.Players[p1.ID].Connected {
		t.Fatal("expected p1 connected after register")
	}

	// Fill remaining slots up to maxClients using host connections (wait: host cap is MaxConnsPerHost).
	p2ID := "p2-manual"
	r.Players[p2ID] = &PlayerState{ID: p2ID, PublicID: "p2", Name: "PlayerTwo", Answers: map[int]RoundAnswer{0: {Choice: 0, Correct: true}}}
	for i := 0; i < maxClients-1; i++ {
		c := &ClientConn{ID: "h", IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)}
		r.addClient(c)
	}
	// Also test replacing sharedConn with p2 while at capacity.
	p2Conn := &ClientConn{ID: p2ID, IsHost: false, Conn: sharedConn, SendCh: make(chan []byte, 2)}
	// Ensure len(r.Clients) reaches maxClients after removing oldClient by adding one extra direct entry.
	r.addClient(&ClientConn{ID: p2ID, IsHost: false, Conn: new(websocket.Conn), SendCh: make(chan []byte, 2)})
	r.handleRegister(p2Conn)
	if r.Players[p1.ID].Connected {
		t.Fatal("expected old p1 to be marked disconnected when replaced by p2 on same conn")
	}
	if !p2Conn.closed.Load() {
		t.Fatal("expected rejected p2Conn SendCh to be closed when room at maxClients")
	}

	// CalculateScore boundary matrix.
	if got := CalculateScore("speed", -5*time.Second, 20*time.Second, 1); got != 1000 {
		t.Fatalf("negative elapsed speed score = %d, want 1000", got)
	}
	if got := CalculateScore("speed", 60*time.Second, 20*time.Second, 6); got != 1000 {
		t.Fatalf("clamped speed + capped streak score = %d, want 1000", got)
	}
	if got := CalculateScore("speed", 10*time.Second, 0, 2); got != 1100 {
		t.Fatalf("zero duration speed score = %d, want 1100", got)
	}
	if got := CalculateScore("standard", 10*time.Second, 20*time.Second, 5); got != 1400 {
		t.Fatalf("standard streak 5 score = %d, want 1400", got)
	}

	// IsOpenAnswerCorrect Unicode ligatures, combining marks, format chars, wildcard, and numeric tolerances.
	txtQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"Cœur æther Straße"}}
	if !IsOpenAnswerCorrect(txtQ, "coeur\u200b aether strasse") {
		t.Fatal("expected ligature and zero-width folding match")
	}
	nfdQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"cafe"}}
	if !IsOpenAnswerCorrect(nfdQ, "cafe\u0301") {
		t.Fatal("expected NFD combining accent to fold without adding space")
	}
	wildQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}}
	if IsOpenAnswerCorrect(wildQ, "!!!...") || !IsOpenAnswerCorrect(wildQ, "ok") {
		t.Fatal("expected wildcard to reject punctuation-only and accept word")
	}
	numQ := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"bad", "\u22123,5"}, Tolerance: math.NaN()}
	if !IsOpenAnswerCorrect(numQ, "-3.5") || IsOpenAnswerCorrect(numQ, "-3.4") {
		t.Fatal("expected NaN tolerance clamped to 0 with invalid target skipped")
	}
	numNegTol := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: -5}
	if !IsOpenAnswerCorrect(numNegTol, "10") || IsOpenAnswerCorrect(numNegTol, "10.1") {
		t.Fatal("expected negative tolerance clamped to 0")
	}

	// Hub: nil codeGen fallback, GetRoom length 32 vs 33, and SweepExpired with connected vs empty TTL.
	h := NewHubWithMaxRooms(200*time.Millisecond, time.Hour, 4)
	defer h.Close()
	h.mu.Lock()
	h.codeGen = nil
	h.mu.Unlock()

	hr, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom with nil codeGen failed: %v", err)
	}
	if got, ok := h.GetRoom(strings.ToLower(hr.Code)); !ok || got != hr {
		t.Fatalf("GetRoom lowercase failed for %q", hr.Code)
	}
	if _, ok := h.GetRoom(strings.Repeat("A", maxLookupRoomCodeLen)); ok {
		t.Fatal("unexpected hit for 32-char lookup code")
	}
	if _, ok := h.GetRoom(strings.Repeat("A", maxLookupRoomCodeLen+1)); ok {
		t.Fatal("unexpected hit for 33-char lookup code")
	}
	hr.connectedClients.Store(1)
	hr.lastActivityUnixNano.Store(time.Now().UTC().Add(-150 * time.Millisecond).UnixNano())
	if swept := h.SweepExpired(); swept != 0 {
		t.Fatalf("expected connected room not evicted before ttl, swept=%d", swept)
	}
	hr.lastActivityUnixNano.Store(time.Now().UTC().Add(-250 * time.Millisecond).UnixNano())
	if swept := h.SweepExpired(); swept != 1 {
		t.Fatalf("expected connected room evicted past ttl, swept=%d", swept)
	}
}

func TestGameHardenR281ConcurrentMergeOverrideWebhookAndHubRace(t *testing.T) {
	quiz := r281Quiz("speed", []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 30},
		{Index: 1, Type: sheets.QuestionTypeText, Prompt: "Q1", AcceptedAnswers: []string{"alpha"}, CorrectAnswer: "alpha", TimeSec: 30},
	})
	h := NewHubWithMaxRooms(5*time.Minute, time.Hour, 10)
	defer h.Close()

	r, err := h.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	ctx := context.Background()

	var players []PlayerState
	for i := 0; i < 6; i++ {
		p, err := r.JoinPlayer(ctx, "Runner"+string(rune('A'+i)))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players = append(players, p)
		r.Register(r281NewClient(p.ID, false, 16))
	}
	r.Register(r281NewClient("host-1", true, 32))
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	client := &http.Client{
		Transport: r281RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/nil" {
				return nil, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				p := players[(id+i)%len(players)]
				r.SendInbound(InboundMsg{
					PlayerID:      p.ID,
					Type:          "PLAYER_ANSWER",
					QuestionIndex: i % 2,
					Choice:        i % 3,
					Text:          "alpha",
				})
				_, _ = r.Standings(ctx)
				_, _ = r.Info(ctx)
				_, _, _ = r.PlayerSession(ctx, p.ID)
				_, _ = r.QuestionSnapshot(ctx, i%2)
				_, _ = h.GetRoom(r.Code)
				_ = h.SweepExpired()
				urlStr := "https://example.invalid/ok"
				if i%3 == 0 {
					urlStr = "https://example.invalid/nil"
				}
				r.postWebhookSummaryWithClient(client, urlStr, r.Code, "R281", []PlayerState{p})
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		correct := true
		for i := 0; i < 10; i++ {
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: players[0].PublicID, Correct: &correct})
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
		}
		r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: players[5].PublicID, TargetPlayerID: players[0].PublicID})
	}()
	wg.Wait()
	r.Stop()
}
