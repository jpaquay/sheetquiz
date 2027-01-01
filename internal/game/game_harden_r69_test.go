package game

import (
	"context"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r69TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "r69-sheet",
		Title:          "R69 Hardening Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      20,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1?",
				Options:      []string{"A", "B"},
				CorrectIndex: 1,
				TimeSec:      20,
			},
		},
	}
}

func TestGameHardenR69OverrideRecomputesActiveQuestionPoints(t *testing.T) {
	quiz := r69TestQuiz()
	r := NewRoom("R69A", quiz)
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	player := r.Players[p.ID]
	other, err := r.handleJoin("Bob")
	if err != nil {
		t.Fatalf("handleJoin Bob: %v", err)
	}
	player.Connected = true
	r.Players[other.ID].Connected = true

	// Start Q0, Alice answers correctly, host reveals Q0 (streak=1, pts=1000).
	r.QIndex = 0
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionReveal || player.Score != 1000 || player.Streak != 1 {
		t.Fatalf("after Q0 reveal: phase=%s score=%d streak=%d, want QUESTION_REVEAL/1000/1", r.Phase, player.Score, player.Streak)
	}

	// Move to Q1 active; Alice answers correctly while Q1 is still unrevealed (cached streak=2 -> 1100 pts).
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	if got := player.Answers[1].Points; got != 1100 {
		t.Fatalf("Q1 cached points before override = %d, want 1100", got)
	}

	// Override Q0 to false while Q1 is active and unrevealed -> Q1 cached points must drop to 1000 (streak=1).
	wrong := false
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: p.ID,
		Correct:        &wrong,
	}, timer)
	if got := player.Answers[1].Points; got != 1000 {
		t.Fatalf("Q1 cached points after override=false = %d, want 1000", got)
	}
	if player.Score != 0 || player.Streak != 0 {
		t.Fatalf("during Q1 active after override=false: score=%d streak=%d, want 0/0", player.Score, player.Streak)
	}

	// Flip Q0 back to true -> Q1 cached points must be restored to 1100 (streak=2).
	right := true
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: p.ID,
		Correct:        &right,
	}, timer)
	if got := player.Answers[1].Points; got != 1100 {
		t.Fatalf("Q1 cached points after override=true = %d, want 1100", got)
	}

	// Reveal Q1 and confirm final score matches 1000 + 1100 = 2100.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if player.Score != 2100 || player.Streak != 2 {
		t.Fatalf("final score=%d streak=%d, want 2100/2", player.Score, player.Streak)
	}
}

func TestGameHardenR69ReadingStateResetOnPhaseTransitions(t *testing.T) {
	cases := []struct {
		name      string
		msg       InboundMsg
		wantPhase Phase
	}{
		{
			name:      "HOST_PHASE to LOBBY clears reading",
			msg:       InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby},
			wantPhase: PhaseLobby,
		},
		{
			name:      "HOST_PHASE to LEADERBOARD clears reading",
			msg:       InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLeaderboard},
			wantPhase: PhaseLeaderboard,
		},
		{
			name:      "HOST_PHASE to PODIUM clears reading",
			msg:       InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium},
			wantPhase: PhasePodium,
		},
		{
			name:      "HOST_GOTO revealed question clears reading",
			msg:       InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0},
			wantPhase: PhaseQuestionReveal,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRoom("R69R", r69TestQuiz())
			r.WaitForRead = true
			timer := time.NewTimer(time.Hour)
			defer timer.Stop()
			stopTimer(timer)

			// Mark Q0 revealed so HOST_GOTO 0 hits the revealed branch.
			r.QuestionStatuses[0] = QuestionRevealed
			r.CompletedOrder = []int{0}
			r.QIndex = 1
			r.startQuestion(timer, false)
			if !r.Reading || r.readingDuration <= 0 {
				t.Fatalf("expected active reading state, got reading=%v dur=%v", r.Reading, r.readingDuration)
			}

			r.handleInbound(tc.msg, timer)
			if r.Phase != tc.wantPhase {
				t.Fatalf("phase = %s, want %s", r.Phase, tc.wantPhase)
			}
			if r.Reading || r.readingDuration != 0 {
				t.Fatalf("expected reading cleared, got reading=%v dur=%v", r.Reading, r.readingDuration)
			}
		})
	}
}

func TestGameHardenR69ExtendTimerOverflowClamp(t *testing.T) {
	quiz := r69TestQuiz()
	quiz.Questions[0].TimeSec = math.MaxInt
	r := NewRoom("R69T", quiz)
	r.WaitForRead = true
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	r.QIndex = 0
	r.startQuestion(timer, false)
	if !r.Reading || r.readingDuration <= 0 {
		t.Fatalf("expected positive readingDuration, got %v", r.readingDuration)
	}

	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("readingDuration after extend overflow = %v, want %v", r.readingDuration, maxQuestionRemaining)
	}

	// Same overflow guard for pausedRemaining.
	r.Reading = false
	r.Paused = true
	r.pausedRemaining = math.MaxInt64 - time.Second
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if r.pausedRemaining != maxQuestionRemaining {
		t.Fatalf("pausedRemaining after extend overflow = %v, want %v", r.pausedRemaining, maxQuestionRemaining)
	}
}

func TestGameHardenR69UnicodeAndInvalidUTF8Sanitization(t *testing.T) {
	nickCases := []struct {
		name string
		in   string
		want string
	}{
		{"invalid_utf8_only", "\xff\xfe\x80", ""},
		{"invalid_utf8_embedded", "A\xffl\xfeice", "Alice"},
		{"line_separator_zl", "Alice\u2028Bob", "Alice Bob"},
		{"paragraph_separator_zp", "Alice\u2029Bob", "Alice Bob"},
		{"mixed_controls_bidi_invalid", "\u202e\x00\xff\u2028  Clara\u200b  \u2029D\x7f  ", "Clara D"},
		{"valid_accented_utf8", "Renée", "Renée"},
	}
	for _, tc := range nickCases {
		t.Run("nick_"+tc.name, func(t *testing.T) {
			if got := sanitizeNickname(tc.in); got != tc.want {
				t.Fatalf("sanitizeNickname(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	ansCases := []struct {
		name string
		in   string
		want string
	}{
		{"leading_zl_zp", "\u2028\u2029hello", "hello"},
		{"embedded_zl_zp", "hello\u2028world\u2029!", "hello world !"},
		{"invalid_utf8_dropped", "a\xffb\xfec", "abc"},
		{"bidi_and_zwsp_stripped", "\u202eans\u200bwer\u2069", "answer"},
	}
	for _, tc := range ansCases {
		t.Run("ans_"+tc.name, func(t *testing.T) {
			if got := clampAnswerText(tc.in); got != tc.want {
				t.Fatalf("clampAnswerText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Ensure invalid UTF-8 join is rejected as ErrEmptyNickname and cookie reclaim works.
	room := NewRoom("R69U", r69TestQuiz())
	room.Start(context.Background())
	defer room.Stop()

	if _, err := room.JoinPlayer(context.Background(), "\xff\xfe"); err != ErrEmptyNickname {
		t.Fatalf("JoinPlayer invalid UTF-8 err = %v, want ErrEmptyNickname", err)
	}
	p, err := room.JoinPlayer(context.Background(), "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer Alice: %v", err)
	}
	reclaimed, ok, err := room.JoinOrReclaimPlayer(context.Background(), "\xff\xfe", p.ID)
	if err != nil || !ok || reclaimed.ID != p.ID {
		t.Fatalf("cookie reclaim with invalid UTF-8 name = (%+v, %v, %v), want reclaimed %s", reclaimed, ok, err, p.ID)
	}

	// Race stress on sanitizers and room operations.
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_ = sanitizeNickname("A\xffl\u2028ice" + strings.Repeat("\u200b", id%3))
			_ = clampAnswerText("\u2029ok\xff\u2028val")
			_, _ = room.Info(context.Background())
		}(i)
	}
	wg.Wait()
}
