package game

import (
	"context"
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r274ClientConn(id string, isHost bool) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   &websocket.Conn{},
		SendCh: make(chan []byte, 32),
	}
}

func r274StoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	return t
}

func r274QuizSpec() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID:        "sheet-r274",
		Title:          "R274 Quiz",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{
				Index:            0,
				Type:             sheets.QuestionTypeMCQ,
				Prompt:           "Q0",
				Options:          []string{"A", "B", "C", "D"},
				CorrectIndex:     1,
				TimeSec:          20,
				PointsMultiplier: 1.5,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Q1",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"cafe", "bistro"},
				CorrectAnswer:   "cafe",
				TimeSec:         20,
			},
			{
				Index:           2,
				Type:            sheets.QuestionTypeNumber,
				Prompt:          "Q2",
				CorrectIndex:    -1,
				AcceptedAnswers: []string{"1.234,5", "1234.5"},
				CorrectAnswer:   "1234.5",
				Tolerance:       0.5,
				TimeSec:         20,
			},
		},
	}
}

func TestGameHardenR274PauseExtendAndOverrideRecomputeActiveQuestion(t *testing.T) {
	quiz := r274QuizSpec()
	r := NewRoom("R274A", quiz)
	timer := r274StoppedTimer()
	defer timer.Stop()

	p, _, err := r.handleJoinWithCookie("UnitOne", "")
	if err != nil {
		t.Fatalf("join failed: %v", err)
	}
	c := r274ClientConn(p.ID, false)
	r.handleRegister(c)

	t.Run("HOST_OVERRIDE_ANSWER updates active unrevealed question streak points", func(t *testing.T) {
		r.QIndex = 0
		r.startQuestion(timer, false)
		// Player answers Q0 wrong, then Q0 is revealed.
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected reveal after lone player answered Q0, got %s", r.Phase)
		}
		if got := r.Players[p.ID].Score; got != 0 {
			t.Fatalf("expected score 0 after wrong Q0, got %d", got)
		}

		// Start Q1 (active, with a second disconnected player so Q1 stays active? Actually add c2 so auto-reveal doesn't fire).
		p2, _, err := r.handleJoinWithCookie("UnitTwo", "")
		if err != nil {
			t.Fatalf("join p2 failed: %v", err)
		}
		c2 := r274ClientConn(p2.ID, false)
		r.handleRegister(c2)

		r.QIndex = 1
		r.startQuestion(timer, false)
		r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "CAF\u00c9"}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected Q1 to stay active while UnitTwo has not answered, got %s", r.Phase)
		}
		q1Before := r.Players[p.ID].Answers[1].Points

		// Override Q0 from false -> true while Q1 is still active and already answered by UnitOne.
		okTrue := true
		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_OVERRIDE_ANSWER",
			QuestionIndex:  0,
			TargetPlayerID: p.ID,
			Correct:        &okTrue,
		}, timer)

		q0Pts := r.Players[p.ID].Answers[0].Points
		q1After := r.Players[p.ID].Answers[1].Points
		if q0Pts <= 0 {
			t.Fatalf("expected positive Q0 points after override=true, got %d", q0Pts)
		}
		// Streak bonus on Q1 should increase by +100 when Q0 flips to correct.
		if q1After != q1Before+100 {
			t.Fatalf("expected active Q1 points to bump by +100 streak bonus: before=%d after=%d", q1Before, q1After)
		}
		if r.Players[p.ID].Score != q0Pts {
			t.Fatalf("expected visible Score to reflect only revealed Q0 (%d), got %d", q0Pts, r.Players[p.ID].Score)
		}

		// Flipping Q0 back to false removes the +100 streak bonus from active Q1.
		okFalse := false
		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_OVERRIDE_ANSWER",
			QuestionIndex:  0,
			TargetPlayerID: p.ID,
			Correct:        &okFalse,
		}, timer)
		if got := r.Players[p.ID].Answers[1].Points; got != q1Before {
			t.Fatalf("expected active Q1 points restored to %d after Q0=false, got %d", q1Before, got)
		}
		r.handleUnregister(c2, timer)
	})

	t.Run("HOST_EXTEND_TIMER saturates safely while reading and paused", func(t *testing.T) {
		r.WaitForRead = true
		r.QIndex = 2
		r.startQuestion(timer, false)
		if !r.Reading {
			t.Fatal("expected reading phase")
		}
		// Force near-cap readingDuration and extend.
		r.readingDuration = maxQuestionRemaining - 5*time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
		if r.readingDuration != maxQuestionRemaining {
			t.Fatalf("expected readingDuration capped at %v, got %v", maxQuestionRemaining, r.readingDuration)
		}
		// Negative readingDuration still clamps to maxQuestionRemaining cleanly.
		r.readingDuration = -time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10}, timer)
		if r.readingDuration != maxQuestionRemaining {
			t.Fatalf("expected negative readingDuration clamped to %v, got %v", maxQuestionRemaining, r.readingDuration)
		}

		// Invalid extension values (0, negative, >300) are ignored.
		r.readingDuration = 12 * time.Second
		for _, bad := range []int{0, -5, 301} {
			r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: bad}, timer)
		}
		if r.readingDuration != 12*time.Second {
			t.Fatalf("invalid extend values modified readingDuration: %v", r.readingDuration)
		}

		// Begin timer, pause, saturate pausedRemaining, resume when rem==0 triggers reveal.
		r.beginQuestionTimer(timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		if !r.Paused {
			t.Fatal("expected paused state")
		}
		r.pausedRemaining = maxQuestionRemaining - 2*time.Second
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 30}, timer)
		if r.pausedRemaining != maxQuestionRemaining {
			t.Fatalf("expected pausedRemaining capped at %v, got %v", maxQuestionRemaining, r.pausedRemaining)
		}
		r.pausedRemaining = 0
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected resume with rem==0 to transition to reveal, got %s", r.Phase)
		}
	})
}

func TestGameHardenR274MergePlayerPriorityAndApplyRoomConfigGuards(t *testing.T) {
	quiz := r274QuizSpec()
	r := NewRoom("R274B", quiz)
	timer := r274StoppedTimer()
	defer timer.Stop()

	// Practice count clamps to [0, 2] in lobby with no answers.
	neg := -3
	if err := r.applyRoomConfig(nil, &neg, "en"); err != nil {
		t.Fatalf("applyRoomConfig(-3) error: %v", err)
	}
	if r.PracticeCount != 0 || len(r.Quiz.Questions) != 3 {
		t.Fatalf("expected 0 practice questions, got count=%d total=%d", r.PracticeCount, len(r.Quiz.Questions))
	}
	big := 99
	if err := r.applyRoomConfig(nil, &big, "fr"); err != nil {
		t.Fatalf("applyRoomConfig(99) error: %v", err)
	}
	if r.PracticeCount != 2 || len(r.Quiz.Questions) != 5 {
		t.Fatalf("expected 2 practice questions, got count=%d total=%d", r.PracticeCount, len(r.Quiz.Questions))
	}
	// Reset back to 0 practice questions before testing merge.
	zero := 0
	if err := r.applyRoomConfig(nil, &zero, "en"); err != nil {
		t.Fatalf("applyRoomConfig(0) error: %v", err)
	}

	src, _, err := r.handleJoinWithCookie("UnitSrc", "")
	if err != nil {
		t.Fatalf("join src failed: %v", err)
	}
	dst, _, err := r.handleJoinWithCookie("UnitDst", "")
	if err != nil {
		t.Fatalf("join dst failed: %v", err)
	}
	srcConn := r274ClientConn(src.ID, false)
	dstConn := r274ClientConn(dst.ID, false)
	r.handleRegister(srcConn)
	r.handleRegister(dstConn)

	// Q0: src right, dst wrong -> merge picks src.
	r.QIndex = 0
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: src.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1}, timer)
	r.handleInbound(InboundMsg{PlayerID: dst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected reveal after both answered Q0, got %s", r.Phase)
	}

	// Q1: dst right, src wrong -> merge keeps dst.
	r.QIndex = 1
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: dst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "bistro"}, timer)
	r.handleInbound(InboundMsg{PlayerID: src.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Text: "wrong"}, timer)

	// Q2: only src answers (numeric EU comma format with tolerance) while Q2 stays active -> merge transfers answer and auto-reveals.
	r.QIndex = 2
	r.startQuestion(timer, false)
	r.handleInbound(InboundMsg{PlayerID: src.ID, Type: "PLAYER_ANSWER", QuestionIndex: 2, Text: "1.234,8"}, timer)
	if r.Phase != PhaseQuestionActive {
		t.Fatalf("expected Q2 active before merge, got %s", r.Phase)
	}

	// Self-merge is a no-op.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: dst.ID, TargetPlayerID: dst.ID}, timer)
	if _, ok := r.Players[dst.ID]; !ok {
		t.Fatal("self-merge must not delete target player")
	}

	// Real merge: kicks src, sends KICKED(reason=merged), merges best answers, auto-reveals Q2.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: src.ID, TargetPlayerID: dst.ID}, timer)
	if _, ok := r.Players[src.ID]; ok {
		t.Fatal("expected source player removed after merge")
	}
	if _, kicked := r.kickedIDs[src.ID]; !kicked {
		t.Fatal("expected source player id recorded as kicked after merge")
	}
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected merge to trigger auto-reveal for Q2, got %s", r.Phase)
	}
	merged := r.Players[dst.ID]
	if !merged.Answers[0].Correct || !merged.Answers[1].Correct || !merged.Answers[2].Correct {
		t.Fatalf("expected all 3 answers correct after merge, got %+v", merged.Answers)
	}
	if merged.Streak != 3 {
		t.Fatalf("expected streak 3 after merge, got %d", merged.Streak)
	}

	// Drain srcConn and verify KICKED reason="merged".
	var sawMerged bool
	for {
		select {
		case raw, ok := <-srcConn.SendCh:
			if !ok {
				goto doneDrain
			}
			var frame struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal(raw, &frame) == nil && frame.Type == "KICKED" && frame.Reason == "merged" {
				sawMerged = true
			}
		default:
			goto doneDrain
		}
	}
doneDrain:
	if !sawMerged {
		t.Fatal("expected KICKED frame with reason=merged on source connection")
	}
	// PracticeCount cannot be mutated after answers exist even in Lobby.
	r.Phase = PhaseLobby
	one := 1
	_ = r.applyRoomConfig(nil, &one, "en")
	if r.PracticeCount != 0 {
		t.Fatalf("expected practice count locked after answers exist, got %d", r.PracticeCount)
	}
}

func TestGameHardenR274ModelOpenAnswerUnicodeAndExtremeValues(t *testing.T) {
	// Ligatures, uppercase sharp S, Turkish dotted I, NFD combining marks, and invisible Cf runes.
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"oeuvre", "strasse", "istanbul", "cafe"},
	}
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"\u0152uvre", true},            // Œuvre -> oeuvre
		{"STRA\u1e9eE", true},           // STRAẞE -> strasse
		{"\u0130stanbul", true},         // İstanbul -> istanbul
		{"c\u200baf\u00e9\u0301", true}, // ZWSP + combining acute
		{"\u200b\u200e  ", false},       // invisible-only
		{"  \t\n ", false},              // whitespace-only
		{"\u00c6ther", false},           // æther not in accepted list
	} {
		if got := IsOpenAnswerCorrect(qText, tc.in); got != tc.want {
			t.Errorf("IsOpenAnswerCorrect(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	// Wildcard accepted answer still rejects empty/invisible-only input.
	qWild := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{" * "},
	}
	if IsOpenAnswerCorrect(qWild, "\u200b ") {
		t.Fatal("wildcard must not accept invisible-only answer")
	}
	if !IsOpenAnswerCorrect(qWild, "hello") {
		t.Fatal("wildcard must accept non-empty answer")
	}

	// Numeric extreme floats: opposite signs near MaxFloat64 must not overflow into false match.
	qExtreme := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"1e308"},
		Tolerance:       math.Inf(1), // sanitized to 0
	}
	if IsOpenAnswerCorrect(qExtreme, "-1e308") {
		t.Fatal("opposite extreme floats must not match when Inf tolerance sanitizes to 0")
	}
	if !IsOpenAnswerCorrect(qExtreme, "1e308") {
		t.Fatal("exact extreme float should match itself")
	}

	// applyPointsMultiplier rejects NaN/Inf/overflow cleanly.
	if got := applyPointsMultiplier(1000, math.NaN()); got != 1000 {
		t.Fatalf("NaN multiplier returned %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, math.Inf(1)); got != 1000 {
		t.Fatalf("Inf multiplier returned %d, want 1000", got)
	}
	if got := applyPointsMultiplier(1000, 1e12); got != 1000 {
		t.Fatalf("overflow multiplier returned %d, want 1000", got)
	}

	// clampAnswerText strips control/format runes and replaces newlines/separators with spaces.
	if got := clampAnswerText("\n\talpha\u2028beta\u0000gamma\u200b"); got != "alpha betagamma" {
		t.Fatalf("clampAnswerText = %q, want %q", got, "alpha betagamma")
	}
}

func TestGameHardenR274HubEmptyRoomCodeNegativeAndConcurrentLifecycleRace(t *testing.T) {
	if _, err := generateRoomCode(-1); err == nil {
		t.Fatal("expected error for negative room code length")
	}
	if code, err := generateRoomCode(0); err != nil || code != "" {
		t.Fatalf("generateRoomCode(0) = (%q, %v), want (\"\", nil)", code, err)
	}

	hub := NewHubWithMaxRooms(200*time.Millisecond, 50*time.Millisecond, 8)
	defer hub.Close()

	quiz := r274QuizSpec()
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				room, err := hub.CreateRoom(quiz)
				if err != nil {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				p, _, err := room.JoinOrReclaimPlayer(ctx, "Unit"+string(rune('A'+(id%6))), "")
				cancel()
				if err == nil {
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
					room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 1})
				}
				_, _ = hub.GetRoom(room.Code)
				_ = hub.SweepExpired()
			}
		}(g)
	}
	wg.Wait()
}
