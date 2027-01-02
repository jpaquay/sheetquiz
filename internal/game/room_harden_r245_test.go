package game

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r245RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r245RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r245QuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r245-game",
		Title:          "Game R245 Quiz",
		Lang:           "en",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Primary Q1?",
				Options:      []string{"One", "Two", "Three"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Primary Q2?",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"alpha"},
				CorrectAnswer:   "alpha",
				TimeSec:         20,
			},
		},
	}
}

func TestRoomHardenR245ConfigureRoomPracticeBoundsAndLockAfterStart(t *testing.T) {
	r := NewRoom("R245AA", r245QuizSpec())

	// Negative count clamps to 0.
	neg := -5
	waitOn := true
	if err := r.applyRoomConfig(&waitOn, &neg, ""); err != nil {
		t.Fatalf("applyRoomConfig(-5): %v", err)
	}
	if !r.WaitForRead || r.PracticeCount != 0 || len(r.Quiz.Questions) != 2 {
		t.Fatalf("unexpected state after -5: WaitForRead=%v PracticeCount=%d len=%d", r.WaitForRead, r.PracticeCount, len(r.Quiz.Questions))
	}

	// Count > 2 clamps to 2, applies lang override, resets QIndex and QuestionStatuses, preserves BaseQuestions.
	high := 9
	if err := r.applyRoomConfig(nil, &high, "fr"); err != nil {
		t.Fatalf("applyRoomConfig(9): %v", err)
	}
	if r.PracticeCount != 2 || len(r.Quiz.Questions) != 4 || r.QIndex != 0 {
		t.Fatalf("unexpected state after 9: PracticeCount=%d len=%d QIndex=%d", r.PracticeCount, len(r.Quiz.Questions), r.QIndex)
	}
	if len(r.BaseQuestions) != 2 || !strings.Contains(r.Quiz.Questions[0].Prompt, "Échauffement") {
		t.Errorf("expected FR warm-up prepended without mutating BaseQuestions: %+v", r.Quiz.Questions[0])
	}
	scoredTotal, scoredDone := r.scoredProgressCounts()
	if scoredTotal != 2 || scoredDone != 0 {
		t.Errorf("scoredProgressCounts = (%d, %d), want (2, 0)", scoredTotal, scoredDone)
	}

	// Once an answer exists, practiceCount changes are ignored while waitForRead still updates.
	p, err := r.handleJoin("PlayerA")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	r.Players[p.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true}
	zero := 0
	waitOff := false
	if err := r.applyRoomConfig(&waitOff, &zero, "en"); err != nil {
		t.Fatalf("applyRoomConfig after answer: %v", err)
	}
	if r.WaitForRead {
		t.Errorf("expected WaitForRead updated to false even after answer")
	}
	if r.PracticeCount != 2 || len(r.Quiz.Questions) != 4 {
		t.Errorf("expected practiceCount locked after answer, got count=%d len=%d", r.PracticeCount, len(r.Quiz.Questions))
	}

	// Mark a scored question revealed and verify scoredProgressCounts tracks only scored questions.
	r.QuestionStatuses[0] = QuestionRevealed // practice
	r.QuestionStatuses[2] = QuestionRevealed // scored
	scoredTotal, scoredDone = r.scoredProgressCounts()
	if scoredTotal != 2 || scoredDone != 1 {
		t.Errorf("scoredProgressCounts after reveal = (%d, %d), want (2, 1)", scoredTotal, scoredDone)
	}
}

func TestRoomHardenR245WaitForReadReadingPhaseAndBeginTimer(t *testing.T) {
	r := NewRoom("R245BB", r245QuizSpec())
	r.WaitForRead = true
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	host := &ClientConn{IsHost: true, SendCh: make(chan []byte, 16)}
	r.addClient(host)
	p, err := r.handleJoin("PlayerOne")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	pConn := &ClientConn{ID: p.ID, IsHost: false, SendCh: make(chan []byte, 16)}
	r.addClient(pConn)
	r.Players[p.ID].Connected = true

	// beginQuestionTimer when not in Reading phase is a no-op.
	r.beginQuestionTimer(timer)
	if r.Phase != PhaseLobby {
		t.Fatalf("expected no-op in LOBBY, got %s", r.Phase)
	}

	// startQuestion with WaitForRead enters Reading mode with RemainingMs > 0 and EndsAtUnixMs == 0.
	r.startQuestion(timer, false)
	if r.Phase != PhaseQuestionActive || !r.Reading || !r.QStart.IsZero() || !r.QDeadline.IsZero() {
		t.Fatalf("unexpected Reading state: Phase=%s Reading=%v QStart=%v QDeadline=%v", r.Phase, r.Reading, r.QStart, r.QDeadline)
	}
	snap := r.buildStateSyncSnapshot()
	r.sendStateSyncWithSnapshot(pConn, &snap)
	var syncMsg StateSyncMsg
	var raw []byte
	for len(pConn.SendCh) > 0 {
		raw = <-pConn.SendCh
	}
	if err := json.Unmarshal(raw, &syncMsg); err != nil {
		t.Fatalf("unmarshal STATE_SYNC: %v", err)
	}
	if !syncMsg.Reading || syncMsg.RemainingMs <= 0 || syncMsg.EndsAtUnixMs != 0 {
		t.Errorf("unexpected Reading sync payload: Reading=%v RemainingMs=%d EndsAt=%d", syncMsg.Reading, syncMsg.RemainingMs, syncMsg.EndsAtUnixMs)
	}

	// If player has already answered, beginQuestionTimer immediately reveals.
	r.Players[p.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: true, Points: 1000}
	r.beginQuestionTimer(timer)
	if r.Phase != PhaseQuestionReveal || r.Reading {
		t.Errorf("expected immediate reveal when all answered, got Phase=%s Reading=%v", r.Phase, r.Reading)
	}

	// forceReset wipes prior answers and removes from CompletedOrder.
	r.WaitForRead = false
	r.startQuestion(timer, true)
	if r.Phase != PhaseQuestionActive || len(r.CompletedOrder) != 0 {
		t.Errorf("expected active with empty CompletedOrder after forceReset, got Phase=%s Completed=%v", r.Phase, r.CompletedOrder)
	}
	if _, exists := r.Players[p.ID].Answers[0]; exists {
		t.Errorf("expected answer cleared after forceReset")
	}
}

func TestRoomHardenR245NicknameDedupClampAnswerAndQuestionSnapshot(t *testing.T) {
	// sanitizeNickname edge cases.
	gotNick := sanitizeNickname(" \xff\u202eTeam\u2028Alpha\u0007\t\u2029One\u200b ")
	if gotNick != "Team Alpha One" {
		t.Errorf("sanitizeNickname = %q, want %q", gotNick, "Team Alpha One")
	}
	if sanitizeNickname("\u200b\xff\x01") != "" {
		t.Errorf("expected empty nickname for unsafe-only input")
	}
	longNick := sanitizeNickname(strings.Repeat("Z", maxNicknameRunes+10))
	if utf8.RuneCountInString(longNick) != maxNicknameRunes {
		t.Errorf("long nickname len = %d, want %d", utf8.RuneCountInString(longNick), maxNicknameRunes)
	}

	// deduplicateName handles case-insensitive collisions and keeps max-length names within maxNicknameRunes.
	r := NewRoom("R245CC", r245QuizSpec())
	baseMax := strings.Repeat("M", maxNicknameRunes)
	r.Players["id1"] = &PlayerState{ID: "id1", Name: baseMax}
	dedup2 := r.deduplicateName(strings.ToLower(baseMax))
	if utf8.RuneCountInString(dedup2) > maxNicknameRunes || !strings.HasSuffix(dedup2, " #2") {
		t.Errorf("deduplicateName(#2) = %q (len=%d)", dedup2, utf8.RuneCountInString(dedup2))
	}
	r.Players["id2"] = &PlayerState{ID: "id2", Name: dedup2}
	dedup3 := r.deduplicateName(baseMax)
	if !strings.HasSuffix(dedup3, " #3") || utf8.RuneCountInString(dedup3) > maxNicknameRunes {
		t.Errorf("deduplicateName(#3) = %q", dedup3)
	}

	// clampAnswerText skips leading controls/whitespace/Zl/Zp without eating budget, replaces internal ones with space.
	prefixNoise := " \t\n\r\u2028\u2029\x00\u200b\xff"
	payload := strings.Repeat("a", maxAnswerTextRunes+10)
	clamped := clampAnswerText(prefixNoise + payload)
	if utf8.RuneCountInString(clamped) != maxAnswerTextRunes {
		t.Errorf("clampAnswerText len = %d, want %d", utf8.RuneCountInString(clamped), maxAnswerTextRunes)
	}
	if got := clampAnswerText("  hi\u2028there\t\xff\u200d!  "); got != "hi there !" {
		t.Errorf("clampAnswerText internal = %q, want %q", got, "hi there !")
	}

	// buildQuestionSnapshot error bounds, empty type default, redaction, and defensive Options copy.
	var nilRoom *Room
	if _, err := nilRoom.buildQuestionSnapshot(0); !errors.Is(err, ErrInvalidQuestion) {
		t.Errorf("nil room err = %v, want ErrInvalidQuestion", err)
	}
	if _, err := r.buildQuestionSnapshot(-1); !errors.Is(err, ErrInvalidQuestion) {
		t.Errorf("negative index err = %v, want ErrInvalidQuestion", err)
	}
	if _, err := r.buildQuestionSnapshot(99); !errors.Is(err, ErrInvalidQuestion) {
		t.Errorf("oob index err = %v, want ErrInvalidQuestion", err)
	}
	r.Quiz.Questions[0].Type = ""
	unrev, err := r.buildQuestionSnapshot(0)
	if err != nil {
		t.Fatalf("buildQuestionSnapshot(0): %v", err)
	}
	if unrev.Type != sheets.QuestionTypeMCQ || unrev.Revealed || unrev.CorrectIndex != -1 || unrev.CorrectAnswer != "" {
		t.Errorf("unrevealed snapshot leaked or wrong default: %+v", unrev)
	}
	unrev.Options[0] = "MUTATED"
	if r.Quiz.Questions[0].Options[0] == "MUTATED" {
		t.Errorf("buildQuestionSnapshot did not copy Options slice")
	}

	r.QuestionStatuses[0] = QuestionRevealed
	r.QuestionStatuses[1] = QuestionRevealed
	revMCQ, _ := r.buildQuestionSnapshot(0)
	if !revMCQ.Revealed || revMCQ.CorrectIndex != 1 || revMCQ.CorrectAnswer != "Two" {
		t.Errorf("revealed MCQ mismatch: %+v", revMCQ)
	}
	revText, _ := r.buildQuestionSnapshot(1)
	if !revText.Revealed || revText.CorrectIndex != -1 || revText.CorrectAnswer != "alpha" {
		t.Errorf("revealed text mismatch: %+v", revText)
	}
}

func TestRoomHardenR245StateSyncSelfViewHostNavCacheAndNextUnrevealed(t *testing.T) {
	// applyPointsMultiplier edge values.
	if got := applyPointsMultiplier(1000, math.NaN()); got != 1000 {
		t.Errorf("NaN mult = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, math.Inf(1)); got != 1000 {
		t.Errorf("Inf mult = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, 0); got != 1000 {
		t.Errorf("0 mult = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, 1); got != 1000 {
		t.Errorf("1 mult = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, 1e12); got != 1000 {
		t.Errorf("overflow mult = %d, want 1000", got)
	}
	if got := applyPointsMultiplier(750, 1.5); got != 1125 {
		t.Errorf("1.5 mult = %d, want 1125", got)
	}

	r := NewRoom("R245DD", r245QuizSpec())
	// nextUnrevealedQuestion wrap-around and exhausted case.
	r.QuestionStatuses[1] = QuestionRevealed
	if next, ok := r.nextUnrevealedQuestion(1); !ok || next != 0 {
		t.Errorf("nextUnrevealedQuestion(1) = (%d, %v), want (0, true)", next, ok)
	}
	r.QuestionStatuses[0] = QuestionRevealed
	if next, ok := r.nextUnrevealedQuestion(0); ok || next != 0 {
		t.Errorf("nextUnrevealedQuestion(all revealed) = (%d, %v), want (0, false)", next, ok)
	}

	// Host sync caching and player Self redaction during active question.
	r.QuestionStatuses[0] = QuestionActive
	r.Phase = PhaseQuestionActive
	r.QIndex = 0
	r.Paused = true
	r.pausedRemaining = 7 * time.Second
	p, _ := r.handleJoin("PlayerSelf")
	r.Players[p.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: true, Points: 999}
	r.Players[p.ID].RankDelta = 3

	host1 := &ClientConn{IsHost: true, SendCh: make(chan []byte, 4)}
	host2 := &ClientConn{IsHost: true, SendCh: make(chan []byte, 4)}
	pConn := &ClientConn{ID: p.ID, IsHost: false, SendCh: make(chan []byte, 4)}
	snap := r.buildStateSyncSnapshot()
	r.sendStateSyncWithSnapshot(host1, &snap)
	if len(snap.hostSyncBytes) == 0 {
		t.Fatalf("expected hostSyncBytes cached after first host send")
	}
	r.sendStateSyncWithSnapshot(host2, &snap)
	r.sendStateSyncWithSnapshot(pConn, &snap)

	var pMsg StateSyncMsg
	if err := json.Unmarshal(<-pConn.SendCh, &pMsg); err != nil {
		t.Fatalf("unmarshal player sync: %v", err)
	}
	if !pMsg.Paused || pMsg.RemainingMs != 7000 || pMsg.EndsAtUnixMs != 0 {
		t.Errorf("unexpected paused state: %+v", pMsg)
	}
	if pMsg.Self == nil || pMsg.Self.RankDelta != 0 || pMsg.Self.LastDelta != 0 || pMsg.Self.LastCorrect || !pMsg.Self.HasAnswered {
		t.Errorf("expected Self deltas hidden while active, got %+v", pMsg.Self)
	}
}

func TestRoomHardenR245WebhookDeliveryEdgeCases(t *testing.T) {
	r := NewRoom("R245EE", r245QuizSpec())
	standings := []PlayerState{
		{ID: "secret-player-id-1", PublicID: "pub-1", Name: "TeamOne", Score: 1200, Streak: 2},
	}

	// Safe no-ops / logged error paths.
	r.postWebhookSummaryWithClient(nil, "https://hooks.example.com", "R245EE", "Title", standings)
	r.postWebhookSummaryWithClient(&http.Client{}, "   ", "R245EE", "Title", standings)
	r.postWebhookSummaryWithClient(&http.Client{
		Transport: r245RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, nil
		}),
	}, "https://hooks.example.com", "R245EE", "Title", standings)
	r.postWebhookSummaryWithClient(&http.Client{
		Transport: r245RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("network down")
		}),
	}, "https://hooks.example.com", "R245EE", "Title", standings)

	for _, status := range []int{http.StatusNoContent, http.StatusInternalServerError} {
		r.postWebhookSummaryWithClient(&http.Client{
			Transport: r245RoundTripFunc(func(*http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(status)
				return rec.Result(), nil
			}),
		}, "https://hooks.example.com", "R245EE", "Title", standings)
	}

	// 200 OK with >64 KiB body drained and outbound JSON redacts internal IDs.
	var capturedBody []byte
	r.postWebhookSummaryWithClient(&http.Client{
		Transport: r245RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			capturedBody, _ = io.ReadAll(req.Body)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString(strings.Repeat("x", 70<<10))
			return rec.Result(), nil
		}),
	}, "https://hooks.example.com/hook", "R245EE", "Title", standings)

	bodyStr := string(capturedBody)
	if strings.Contains(bodyStr, "secret-player-id-1") || strings.Contains(bodyStr, "pub-1") {
		t.Errorf("webhook payload leaked internal player IDs: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"name":"TeamOne"`) || !strings.Contains(bodyStr, `"rank":1`) {
		t.Errorf("webhook payload missing expected standing: %s", bodyStr)
	}
}

func TestRoomHardenR245ConcurrentConfigSnapshotAndLifecycleRace(t *testing.T) {
	r := NewRoom("R245FF", r245QuizSpec())
	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)
	defer func() {
		cancel()
		r.Stop()
	}()

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				waitFlag := (id+i)%2 == 0
				pCount := (id + i) % 3
				_ = r.ConfigureRoom(ctx, &waitFlag, &pCount, "en")
				_ = r.SetWaitForRead(!waitFlag)
				_, _ = r.QuestionSnapshot(ctx, i%2)
				_, _ = r.Info(ctx)
				_, _ = r.Standings(ctx)
			}
		}(g)
	}
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p, err := r.JoinPlayer(ctx, "RaceTeam"+string(rune('A'+id)))
			if err != nil {
				return
			}
			c := &ClientConn{ID: p.ID, IsHost: false, SendCh: make(chan []byte, 32)}
			r.Register(c)
			_ = r.SendInbound(InboundMsg{PlayerID: p.ID, Type: "SUBMIT_ANSWER", QuestionIndex: 0, Choice: 0})
			r.Unregister(c)
		}(g)
	}
	wg.Wait()
}
