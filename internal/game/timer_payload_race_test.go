package game

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestTimerPauseResumeExtendEdgeCases(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Timer Hardening",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
			{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 1, TimeSec: 15},
		},
	}

	r := NewRoom("TMR1", quiz)
	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 64)}
	r.handleRegister(c)

	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	// WaitForRead: HOST_EXTEND_TIMER during Reading accumulates and caps at maxQuestionRemaining.
	r.WaitForRead = true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	if !r.Reading || r.readingDuration != 20*time.Second {
		t.Fatalf("expected reading=true dur=20s, got reading=%v dur=%v", r.Reading, r.readingDuration)
	}
	for i := 0; i < 6; i++ {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	}
	if r.readingDuration != maxQuestionRemaining {
		t.Fatalf("readingDuration = %v, want cap %v", r.readingDuration, maxQuestionRemaining)
	}

	// HOST_START_TIMER with mismatched ExpectedQuestionIndex is ignored.
	wrongIdx := 1
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx}, timer)
	if !r.Reading {
		t.Fatal("stale ExpectedQuestionIndex must not end reading phase")
	}

	// Matching ExpectedQuestionIndex begins timer with the capped readingDuration.
	okIdx := 0
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &okIdx}, timer)
	if r.Reading || r.Phase != PhaseQuestionActive {
		t.Fatalf("expected active running round, got reading=%v phase=%s", r.Reading, r.Phase)
	}
	if rem := time.Until(r.QDeadline); rem < maxQuestionRemaining-2*time.Second || rem > maxQuestionRemaining+time.Second {
		t.Fatalf("started timer remaining = %v, want ~%v", rem, maxQuestionRemaining)
	}

	// Negative clock skew on resume (pausedAt in the future) must NOT shift QStart backwards.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.Paused {
		t.Fatal("expected Paused=true")
	}
	origStart := r.QStart
	r.pausedAt = time.Now().UTC().Add(5 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Paused {
		t.Fatal("expected Paused=false after resume")
	}
	if r.QStart.Before(origStart) {
		t.Fatalf("QStart shifted backwards on negative clock skew: got %v < %v", r.QStart, origStart)
	}

	// Pausing at expired deadline clamps pausedRemaining to 0; extending while paused grants time without auto-reveal.
	r.QDeadline = time.Now().UTC().Add(-20 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.pausedRemaining != 0 {
		t.Fatalf("pausedRemaining = %v, want 0", r.pausedRemaining)
	}
	for i := 0; i < 6; i++ {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	}
	if r.pausedRemaining != maxQuestionRemaining {
		t.Fatalf("pausedRemaining = %v, want cap %v", r.pausedRemaining, maxQuestionRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Phase != PhaseQuestionActive || r.Paused {
		t.Fatalf("expected active resumed round after paused extend, got phase=%s paused=%v", r.Phase, r.Paused)
	}

	// Extending a live round expired well past delta bases new deadline from now (not stale QDeadline).
	r.QDeadline = time.Now().UTC().Add(-30 * time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 10}, timer)
	if rem := time.Until(r.QDeadline); rem < 8*time.Second || rem > 11*time.Second {
		t.Fatalf("extended overdue round remaining = %v, want ~10s", rem)
	}

	// Repeated live extends also cap at maxQuestionRemaining.
	for i := 0; i < 6; i++ {
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
	}
	if rem := time.Until(r.QDeadline); rem > maxQuestionRemaining+time.Second {
		t.Fatalf("live QDeadline remaining = %v exceeded cap %v", rem, maxQuestionRemaining)
	}

	// Non-host pause/extend attempts are ignored.
	deadlineBefore := r.QDeadline
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "HOST_PAUSE"}, timer)
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if r.Paused || !r.QDeadline.Equal(deadlineBefore) {
		t.Fatal("non-host timer controls mutated room state")
	}
}

func TestTimerConcurrentPauseExtendRace(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Timer Race",
		DefaultTimeSec: 20,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 20},
		},
	}

	room := NewRoom("TRC1", quiz)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	room.Start(ctx)
	defer room.Stop()

	p, err := room.JoinPlayer(ctx, "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 128)}
	room.Register(c)
	go func() {
		for range c.SendCh {
		}
	}()

	room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0})

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				switch (id + i) % 4 {
				case 0:
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
				case 1:
					room.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
				case 2:
					room.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0})
				case 3:
					_, _ = room.Info(ctx)
				}
			}
		}(g)
	}
	wg.Wait()

	if info, err := room.Info(ctx); err != nil || info.RoomCode != "TRC1" {
		t.Fatalf("room unhealthy after concurrent timer storm: info=%+v err=%v", info, err)
	}
}

func TestClampAnswerTextControlCharsInvalidUTF8AndBounds(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"control chars only", "\x00\x01\x07\x1b\x1f\x7f\u0085", ""},
		{"unicode Cf bidi and zero-width only", "\u200b\u202e\u2066\u2069\ufeff\u00ad", ""},
		{"unicode Cf embedded stripped", "\u202ePa\u200bris\ufeff\u00ad", "Paris"},
		{"invalid utf8 only", "\xff\xfe\xfd", ""},
		{"ansi and nul stripped", "Café\x00\x07\x1b 🎉", "Café 🎉"},
		{"whitespace controls normalized", "  \tfoo\n\rbar\t  ", "foo  bar"},
		{"leading spaces ignored before cap", "   " + strings.Repeat("a", 130), strings.Repeat("a", 120)},
		{"multibyte capped at 120 valid runes", strings.Repeat("é", 150), strings.Repeat("é", 120)},
		{"oversized mixed invalid bytes and emoji", "\xff" + strings.Repeat("🎯", 200) + "\x00", strings.Repeat("🎯", 120)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := clampAnswerText(tc.in)
			if got != tc.want {
				t.Errorf("clampAnswerText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("clampAnswerText(%q) returned invalid UTF-8: %q", tc.in, got)
			}
			if n := utf8.RuneCountInString(got); n > maxAnswerTextRunes {
				t.Errorf("clampAnswerText(%q) rune count = %d > %d", tc.in, n, maxAnswerTextRunes)
			}
		})
	}

	// Verify control-only open-ended submission is rejected as empty_answer and ack text is sanitized.
	quiz := &sheets.QuizSpec{
		Title:          "Sanitize Ack",
		DefaultTimeSec: 20,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeText, Prompt: "Capital?", AcceptedAnswers: []string{"Paris"}, TimeSec: 20},
		},
	}
	r := NewRoom("SAN1", quiz)
	p, err := r.handleJoin("Bob")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	c := &ClientConn{ID: p.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	r.handleRegister(c)
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)
	r.startQuestion(timer, false)

	// Drain initial sync frames.
	drainAck := func() AnswerAckMsg {
		t.Helper()
		for {
			select {
			case raw := <-c.SendCh:
				var ack AnswerAckMsg
				if json.Unmarshal(raw, &ack) == nil && ack.Type == "ANSWER_ACK" {
					return ack
				}
			default:
				t.Fatal("expected ANSWER_ACK frame")
			}
		}
	}

	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "\x00\x07\x1b\xff\xfe"}, timer)
	ack := drainAck()
	if ack.Accepted || ack.Reason != "empty_answer" || ack.Text != "" {
		t.Fatalf("expected empty_answer with sanitized text, got %+v", ack)
	}

	// Zero-width/bidi format-only submission must also be rejected as empty_answer.
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "\u200b\u202e\u2066\ufeff"}, timer)
	ack = drainAck()
	if ack.Accepted || ack.Reason != "empty_answer" || ack.Text != "" {
		t.Fatalf("expected empty_answer for Cf-only text, got %+v", ack)
	}

	// Embedded control and bidi chars in valid answer still grade cleanly and never persist unsafe runes.
	r.handleInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Text: "\u202ePa\x00ris\x07\u200b"}, timer)
	ack = drainAck()
	if !ack.Accepted || ack.Text != "Paris" {
		t.Fatalf("expected accepted sanitized Paris, got %+v", ack)
	}
	if ans := r.Players[p.ID].Answers[0]; !ans.Correct || ans.Text != "Paris" {
		t.Fatalf("stored answer mismatch: %+v", ans)
	}
}
