package game

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r261Client(id string, isHost bool, buf int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, buf),
	}
}

func r261BaseQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:     "sheet-r261",
		Title:       "Quiz R261",
		ScoringMode: "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Scored Q0?",
				Options:      []string{"One", "Two", "Three"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Scored Q1?",
				Options:      []string{"Red", "Blue"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
		},
	}
}

func r261DrainFrames(ch <-chan []byte) []json.RawMessage {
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

type r261RTFunc func(*http.Request) (*http.Response, error)

func (fn r261RTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestGameHardenR261HostMergeAndOverridePracticeIsolation(t *testing.T) {
	t.Parallel()

	room := NewRoom("AB23CD", r261BaseQuiz())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// Toggle practice count in lobby: 0 -> 5 (clamped to 2) -> 1 -> -3 (clamped to 0) -> 1.
	twoOver := 5
	neg := -3
	one := 1
	if err := room.applyRoomConfig(nil, &twoOver, "en"); err != nil {
		t.Fatalf("applyRoomConfig(5): %v", err)
	}
	if room.PracticeCount != 2 || len(room.Quiz.Questions) != 4 || len(room.QuestionStatuses) != 4 {
		t.Fatalf("expected clamped practice=2 total=4, got practice=%d q=%d st=%d", room.PracticeCount, len(room.Quiz.Questions), len(room.QuestionStatuses))
	}
	if err := room.applyRoomConfig(nil, &neg, "fr"); err != nil {
		t.Fatalf("applyRoomConfig(-3): %v", err)
	}
	if room.PracticeCount != 0 || len(room.Quiz.Questions) != 2 {
		t.Fatalf("expected clamped practice=0 total=2, got practice=%d q=%d", room.PracticeCount, len(room.Quiz.Questions))
	}
	if err := room.applyRoomConfig(nil, &one, "en"); err != nil {
		t.Fatalf("applyRoomConfig(1): %v", err)
	}
	if room.PracticeCount != 1 || len(room.Quiz.Questions) != 3 || !room.Quiz.Questions[0].Practice {
		t.Fatalf("expected 1 leading practice question, got practice=%d q=%d", room.PracticeCount, len(room.Quiz.Questions))
	}

	host := r261Client("host-r261", true, 64)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: host}, timer)

	pSrc, _, err := room.handleJoinWithCookie("Player One", "")
	if err != nil {
		t.Fatalf("join pSrc: %v", err)
	}
	pDst, _, err := room.handleJoinWithCookie("Player Two", "")
	if err != nil {
		t.Fatalf("join pDst: %v", err)
	}
	srcConn := r261Client(pSrc.ID, false, 32)
	dstConn := r261Client(pDst.ID, false, 32)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: srcConn}, timer)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: dstConn}, timer)

	// Start practice Q0; pSrc answers wrong, pDst answers right -> auto-reveal.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if room.Phase != PhaseQuestionActive || room.QIndex != 0 {
		t.Fatalf("expected active Q0, got phase=%s q=%d", room.Phase, room.QIndex)
	}
	room.handleInbound(InboundMsg{PlayerID: pSrc.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	room.handleInbound(InboundMsg{PlayerID: pDst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 3}, timer)
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after both answered Q0, got %s", room.Phase)
	}

	// Practice override updates accuracy stats while keeping score and streak at 0.
	overrideTrue := true
	room.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: pSrc.PublicID,
		Correct:        &overrideTrue,
	}, timer)
	qStats := room.computeQuestionStats(0)
	if qStats == nil || qStats.CorrectCount != 2 || qStats.AccuracyPct != 100 {
		t.Fatalf("unexpected practice question stats after override: %+v", qStats)
	}
	if room.Players[pSrc.ID].Score != 0 || room.Players[pSrc.ID].Streak != 0 {
		t.Fatalf("practice override must not award score/streak: %+v", room.Players[pSrc.ID])
	}

	// Practice count must remain frozen even if host returns to LOBBY once answers exist.
	zero := 0
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}, timer)
	if err := room.applyRoomConfig(nil, &zero, "en"); err != nil {
		t.Fatalf("applyRoomConfig frozen: %v", err)
	}
	if room.PracticeCount != 1 || len(room.Quiz.Questions) != 3 {
		t.Fatalf("practice count mutated after answers existed: practice=%d q=%d", room.PracticeCount, len(room.Quiz.Questions))
	}

	// Return to Q0 reveal; HOST_NEXT from practice reveal skips LEADERBOARD and advances to scored Q1.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected Q0 reveal, got %s", room.Phase)
	}
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if room.Phase != PhaseQuestionActive || room.QIndex != 1 {
		t.Fatalf("expected practice reveal HOST_NEXT to jump to active Q1, got phase=%s q=%d", room.Phase, room.QIndex)
	}

	// Self-merge via internal ID + PublicID must be a no-op.
	room.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: pSrc.ID,
		TargetPlayerID: pSrc.PublicID,
	}, timer)
	if _, ok := room.Players[pSrc.ID]; !ok {
		t.Fatal("self-merge must not delete player")
	}

	// pDst answers Q1 correctly; pSrc has not answered Q1 yet.
	// Merging pSrc (unanswered) into pDst (answered) disconnects pSrc and triggers auto-reveal.
	room.handleInbound(InboundMsg{PlayerID: pDst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	room.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: pSrc.PublicID,
		TargetPlayerID: pDst.ID,
	}, timer)
	if room.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after merging remaining unanswered player, got %s", room.Phase)
	}
	if _, ok := room.Players[pSrc.ID]; ok {
		t.Fatal("merged source player must be removed")
	}
	if !srcConn.closed.Load() {
		t.Fatal("merged source connection must be closed")
	}
	// Kicked/merged source cookie must not reclaim.
	if _, ok := room.handlePlayerSession(pSrc.ID); ok {
		t.Fatal("merged source session must be rejected")
	}
	if _, _, err := room.handleJoinWithCookie("Player One", pSrc.ID); err != nil {
		// Rejoining by name creates a brand new player ID (never reuses merged ID).
		t.Fatalf("unexpected error creating new player after merge: %v", err)
	} else {
		for id := range room.Players {
			if id == pSrc.ID {
				t.Fatal("merged source ID must never be resurrected")
			}
		}
	}
	if frames := r261DrainFrames(srcConn.SendCh); len(frames) == 0 || !strings.Contains(string(frames[len(frames)-1]), `"merged"`) {
		t.Fatalf("expected KICKED reason=merged frame on source conn, got %d frames", len(frames))
	}

	// Ensure practice-only quiz reveal HOST_NEXT jumps straight to PODIUM.
	pOnly := &sheets.QuizSpec{
		SheetID: "practice-only-r261",
		Title:   "Practice Only",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Practice:     true,
				Prompt:       "Warmup?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
	poRoom := NewRoom("CD34EF", pOnly)
	poTimer := time.NewTimer(time.Hour)
	defer stopTimer(poTimer)
	poRoom.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, poTimer)
	poRoom.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, poTimer)
	if poRoom.Phase != PhaseQuestionReveal {
		t.Fatalf("expected practice reveal, got %s", poRoom.Phase)
	}
	poRoom.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, poTimer)
	if poRoom.Phase != PhasePodium {
		t.Fatalf("expected practice-only quiz reveal HOST_NEXT -> PODIUM, got %s", poRoom.Phase)
	}
	if stats := poRoom.computePodiumStats(); stats.TotalQuestionsPlayed != 0 || stats.FastestPlayer != nil || stats.LongestStreakPlayer != nil {
		t.Fatalf("unexpected podium stats for practice-only quiz: %+v", stats)
	}
}

func TestGameHardenR261JoinReclaimBoundsAndExtendClamp(t *testing.T) {
	t.Parallel()

	room := NewRoom("EF56GH", r261BaseQuiz())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	sym, _, err := room.handleJoinWithCookie("!!!", "")
	if err != nil {
		t.Fatalf("join symbol-only nickname: %v", err)
	}
	symConn := r261Client(sym.ID, false, 16)
	room.handleLifecycleEvent(roomEvent{kind: roomEventRegister, client: symConn}, timer)
	room.handleLifecycleEvent(roomEvent{kind: roomEventUnregister, client: symConn}, timer)

	// Offline symbol-only nickname must NOT be hijackable without cookie (normKey == "").
	dupSym, reclaimed, err := room.handleJoinWithCookie("!!!", "")
	if err != nil {
		t.Fatalf("second symbol-only join: %v", err)
	}
	if reclaimed || dupSym.ID == sym.ID {
		t.Fatalf("symbol-only nickname must not reclaim offline seat without cookie")
	}

	// Lock room: cookieless join rejected, matching cookie + empty name reclaims, mismatched name does not.
	locked := true
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &locked}, timer)
	if _, _, err := room.handleJoinWithCookie("New Player", ""); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected ErrRoomLocked, got %v", err)
	}
	if got, ok, err := room.handleJoinWithCookie("", sym.ID); err != nil || !ok || got.ID != sym.ID {
		t.Fatalf("expected empty-name cookie reclaim while locked, got (%+v, %v, %v)", got, ok, err)
	}
	if _, _, err := room.handleJoinWithCookie("Different Name", sym.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("expected mismatched-name cookie join while locked -> ErrRoomLocked, got %v", err)
	}

	// HOST_EXTEND_TIMER bounds during Reading and Paused phases.
	room.WaitForRead = true
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if !room.Reading {
		t.Fatal("expected Reading=true")
	}
	room.readingDuration = maxQuestionRemaining - 5*time.Second
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
	if room.readingDuration != maxQuestionRemaining-5*time.Second {
		t.Fatalf("invalid extend seconds should be ignored, got %v", room.readingDuration)
	}
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if room.readingDuration != maxQuestionRemaining {
		t.Fatalf("expected readingDuration clamped to %v, got %v", maxQuestionRemaining, room.readingDuration)
	}

	// Start timer, pause, verify HOST_EXTEND_TIMER clamps pausedRemaining, and resume shifts QStart.
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER"}, timer)
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !room.Paused {
		t.Fatal("expected Paused=true")
	}
	qStartBefore := room.QStart
	room.pausedAt = time.Now().UTC().Add(-2 * time.Second)
	room.pausedRemaining = maxQuestionRemaining - 3*time.Second
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 30}, timer)
	if room.pausedRemaining != maxQuestionRemaining {
		t.Fatalf("expected pausedRemaining clamped to %v, got %v", maxQuestionRemaining, room.pausedRemaining)
	}
	room.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if room.Paused || !room.QStart.After(qStartBefore) {
		t.Fatalf("expected unpause to shift QStart forward: before=%v after=%v paused=%v", qStartBefore, room.QStart, room.Paused)
	}

	// postWebhookSummaryWithClient handles empty URL, nil client, nil response, non-2xx, and redacts internal ID.
	var capturedBody []byte
	client := &http.Client{
		Transport: r261RTFunc(func(req *http.Request) (*http.Response, error) {
			buf := make([]byte, req.ContentLength)
			_, _ = req.Body.Read(buf)
			capturedBody = buf
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Header:     make(http.Header),
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}),
	}
	standings := []PlayerState{{ID: "secret-internal-id", PublicID: "p1", Name: "Player One", Score: 1200, Streak: 2}}
	room.postWebhookSummaryWithClient(client, "", room.Code, room.Quiz.Title, standings)
	room.postWebhookSummaryWithClient(nil, "https://webhook.example.test/hook", room.Code, room.Quiz.Title, standings)
	room.postWebhookSummaryWithClient(&http.Client{Transport: r261RTFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	})}, "https://webhook.example.test/hook", room.Code, room.Quiz.Title, standings)
	room.postWebhookSummaryWithClient(client, "https://webhook.example.test/hook", room.Code, room.Quiz.Title, standings)
	if strings.Contains(string(capturedBody), "secret-internal-id") {
		t.Fatalf("webhook payload leaked internal player ID: %s", string(capturedBody))
	}
	var parsed map[string]any
	if err := json.Unmarshal(capturedBody, &parsed); err != nil {
		t.Fatalf("webhook payload not valid JSON: %v", err)
	}
}

func TestGameHardenR261ConcurrentMergeConfigAndLookupRace(t *testing.T) {
	t.Parallel()

	hub := NewHubWithMaxRooms(10*time.Minute, time.Hour, 4)
	defer hub.Close()

	room, err := hub.CreateRoom(r261BaseQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	ctx := context.Background()

	var players []PlayerState
	for i := range 6 {
		p, err := room.JoinPlayer(ctx, "P"+string(rune('A'+i)))
		if err != nil {
			t.Fatalf("JoinPlayer %d: %v", i, err)
		}
		players = append(players, p)
	}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p := players[id]
			for i := range 15 {
				wait := i%2 == 0
				pc := i % 3
				_ = room.ConfigureRoom(ctx, &wait, &pc, "en")
				_, _ = room.Info(ctx)
				_, _ = room.Standings(ctx)
				_, _ = room.QuestionSnapshot(ctx, 0)
				_, _, _ = room.PlayerSession(ctx, p.ID)
				_, _, _ = room.JoinOrReclaimPlayer(ctx, p.Name, p.ID)
				room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: i % 2})
				_, _ = hub.GetRoom("   ")
				_, _ = hub.GetRoom("AB-23!")
				_, _ = hub.GetRoom(strings.ToLower(room.Code))
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 10 {
			room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
			room.SendInbound(InboundMsg{
				IsHost:         true,
				Type:           "HOST_MERGE_PLAYER",
				SourcePlayerID: players[i%len(players)].PublicID,
				TargetPlayerID: players[(i+1)%len(players)].PublicID,
			})
		}
	}()
	wg.Wait()

	if info, err := room.Info(ctx); err != nil || info.RoomCode != room.Code {
		t.Fatalf("room.Info after concurrent race: (%+v, %v)", info, err)
	}
	if _, ok := hub.GetRoom(room.Code + "\n"); ok {
		// NormalizeRoomCode trims trailing newline, so test interior control char separately.
		if _, ok := hub.GetRoom(room.Code[:2] + "\n" + room.Code[2:]); ok {
			t.Fatal("interior newline must fail GetRoom")
		}
	}
}
