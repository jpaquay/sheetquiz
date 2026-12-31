package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r2RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r2RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func r2NewQuiz(title, scoringMode string, qs []sheets.QuestionSpec) *sheets.QuizSpec {
	if scoringMode == "" {
		scoringMode = "speed"
	}
	return &sheets.QuizSpec{
		SheetID:        "r2-sheet",
		Title:          title,
		Lang:           "en",
		DefaultTimeSec: 20,
		ScoringMode:    scoringMode,
		Questions:      qs,
	}
}

func r2DefaultQuestions() []sheets.QuestionSpec {
	return []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Practice: true, Prompt: "Warm-up MCQ", Options: []string{"Red", "Green"}, CorrectIndex: 1, TimeSec: 15},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Scored MCQ", Options: []string{"A", "B", "C", "D"}, CorrectIndex: 2, Explanation: "C is right", TimeSec: 20},
		{Index: 2, Type: sheets.QuestionTypeText, Prompt: "Scored Text", CorrectIndex: -1, AcceptedAnswers: []string{"Paris", "Ville Lumière"}, CorrectAnswer: "Paris", TimeSec: 25},
		{Index: 3, Type: sheets.QuestionTypeNumber, Prompt: "Scored Number", CorrectIndex: -1, AcceptedAnswers: []string{"42"}, CorrectAnswer: "42", Tolerance: 0.5, TimeSec: 15},
	}
}

func r2AddPlayer(r *Room, id, publicID, name string, connected bool) *PlayerState {
	p := &PlayerState{
		ID:               id,
		PublicID:         publicID,
		Name:             name,
		Connected:        connected,
		HasEverConnected: true,
		AnsweredRound:    -1,
		LastChoice:       -1,
		Answers:          make(map[int]RoundAnswer),
	}
	r.Players[id] = p
	return p
}

func r2NewClient(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

func r2DrainFrames(ch <-chan []byte) [][]byte {
	var out [][]byte
	for {
		select {
		case frame, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, frame)
		default:
			return out
		}
	}
}

func r2NewStoppedTimer() *time.Timer {
	t := time.NewTimer(time.Hour)
	stopTimer(t)
	return t
}

func r2BuildBenchRoom(numPlayers, numQuestions int) *Room {
	qs := make([]sheets.QuestionSpec, numQuestions)
	for i := 0; i < numQuestions; i++ {
		switch i % 3 {
		case 0:
			qs[i] = sheets.QuestionSpec{Index: i, Type: sheets.QuestionTypeMCQ, Practice: i < 2, Prompt: fmt.Sprintf("MCQ %d", i+1), Options: []string{"A", "B", "C", "D"}, CorrectIndex: i % 4, Explanation: "exp", TimeSec: 20}
		case 1:
			qs[i] = sheets.QuestionSpec{Index: i, Type: sheets.QuestionTypeText, Practice: i < 2, Prompt: fmt.Sprintf("Text %d", i+1), CorrectIndex: -1, AcceptedAnswers: []string{"Answer", "Réponse"}, CorrectAnswer: "Answer", TimeSec: 25}
		default:
			qs[i] = sheets.QuestionSpec{Index: i, Type: sheets.QuestionTypeNumber, Practice: i < 2, Prompt: fmt.Sprintf("Num %d", i+1), CorrectIndex: -1, AcceptedAnswers: []string{"42"}, CorrectAnswer: "42", Tolerance: 0.5, TimeSec: 15}
		}
	}
	r := NewRoom("R2BNCH", r2NewQuiz("R2 Benchmark Quiz", "speed", qs))
	now := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	for qIdx := 0; qIdx < numQuestions; qIdx++ {
		r.QuestionStatuses[qIdx] = QuestionRevealed
		r.CompletedOrder = append(r.CompletedOrder, qIdx)
	}
	for i := 0; i < numPlayers; i++ {
		id := fmt.Sprintf("pid-%03d", i)
		p := r2AddPlayer(r, id, fmt.Sprintf("p%d", i+1), fmt.Sprintf("Player-%02d", i%25), i%5 != 0)
		for qIdx := 0; qIdx < numQuestions; qIdx++ {
			correct := (i+qIdx)%3 != 0
			pts := 0
			if correct && !qs[qIdx].Practice {
				pts = 500 + ((i*17 + qIdx*31) % 500)
			}
			ans := RoundAnswer{Correct: correct, Points: pts, ResponseMs: int64(800 + ((i*73 + qIdx*19) % 12000)), AnsweredAt: now}
			if qs[qIdx].Type == sheets.QuestionTypeMCQ {
				ans.Choice = (i + qIdx) % 4
			} else if qs[qIdx].Type == sheets.QuestionTypeText {
				ans.Choice = -1
				ans.Text = "Answer"
			} else {
				ans.Choice = -1
				ans.Text = "42"
			}
			p.Answers[qIdx] = ans
		}
		r.prevRanks[id] = (i % numPlayers) + 1
	}
	r.QIndex = numQuestions - 1
	r.Phase = PhaseQuestionReveal
	r.recomputeAllStats()
	return r
}

func BenchmarkRoomR2SanitizeAndDeduplicateName(b *testing.B) {
	b.Run("sanitize/ascii", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got := sanitizeNickname("  Alice   Smith  "); got != "Alice Smith" {
				b.Fatalf("got %q", got)
			}
		}
	})
	b.Run("sanitize/bidi_zw_control", func(b *testing.B) {
		in := "\u202e\x00Bob\u200b\u2066\t  \x1fBuilder\u2069\u202c"
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got := sanitizeNickname(in); got != "Bob Builder" {
				b.Fatalf("got %q", got)
			}
		}
	})
	b.Run("sanitize/truncate_unicode", func(b *testing.B) {
		in := strings.Repeat("é", 40)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if sanitizeNickname(in) == "" {
				b.Fatal("empty")
			}
		}
	})
	rUnique := NewRoom("DEDUP1", r2NewQuiz("Dedup", "standard", r2DefaultQuestions()))
	for i := 0; i < 50; i++ {
		r2AddPlayer(rUnique, fmt.Sprintf("u-%d", i), fmt.Sprintf("p%d", i+1), fmt.Sprintf("UniquePlayer%d", i), true)
	}
	b.Run("deduplicate/unique_50", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got := rUnique.deduplicateName("Newcomer"); got != "Newcomer" {
				b.Fatalf("got %q", got)
			}
		}
	})
	rCollide := NewRoom("DEDUP2", r2NewQuiz("DedupCollide", "standard", r2DefaultQuestions()))
	base := strings.Repeat("A", maxNicknameRunes)
	r2AddPlayer(rCollide, "c-0", "p1", base, true)
	for i := 2; i <= 50; i++ {
		r2AddPlayer(rCollide, fmt.Sprintf("c-%d", i), fmt.Sprintf("p%d", i), rCollide.deduplicateName(base), true)
	}
	b.Run("deduplicate/collision_50", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if got := rCollide.deduplicateName(base); !strings.HasSuffix(got, "#51") {
				b.Fatalf("got %q", got)
			}
		}
	})
}

func BenchmarkRoomR2SortedLeaderboardAndPublic(b *testing.B) {
	r := r2BuildBenchRoom(100, 10)
	b.Run("reveal_with_rank_delta", func(b *testing.B) {
		r.Phase = PhaseQuestionReveal
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pub := r.publicLeaderboard(r.sortedLeaderboardRaw())
			if len(pub) != 100 {
				b.Fatalf("len=%d", len(pub))
			}
		}
	})
	b.Run("active_redacted", func(b *testing.B) {
		r.Phase = PhaseQuestionActive
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			pub := r.publicLeaderboard(r.sortedLeaderboardRaw())
			if len(pub) != 100 || pub[0].RankDelta != 0 || pub[0].LastDelta != 0 {
				b.Fatal("not redacted")
			}
		}
	})
}

func BenchmarkRoomR2ComputeQuestionAndPodiumStats(b *testing.B) {
	r := r2BuildBenchRoom(100, 10)
	b.Run("question_stats", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if st := r.computeQuestionStats(i % 10); st == nil || st.AnsweredCount != 100 {
				b.Fatalf("unexpected %+v", st)
			}
		}
	})
	b.Run("podium_stats", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if st := r.computePodiumStats(); st == nil || st.TotalQuestionsPlayed != 8 {
				b.Fatalf("unexpected %+v", st)
			}
		}
	})
}

func BenchmarkRoomR2BuildStateSyncSnapshot(b *testing.B) {
	r := r2BuildBenchRoom(50, 10)
	phases := []struct {
		name  string
		phase Phase
		qIdx  int
	}{
		{"lobby", PhaseLobby, 0},
		{"active_mcq", PhaseQuestionActive, 3},
		{"reveal_mcq", PhaseQuestionReveal, 3},
		{"reveal_open", PhaseQuestionReveal, 4},
		{"podium", PhasePodium, 9},
	}
	for _, tc := range phases {
		b.Run(tc.name, func(b *testing.B) {
			r.Phase = tc.phase
			r.QIndex = tc.qIdx
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if snap := r.buildStateSyncSnapshot(); len(snap.playersJSON) == 0 {
					b.Fatal("empty playersJSON")
				}
			}
		})
	}
	b.Run("host_question_nav", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			items, done := r.hostQuestionNav()
			if len(items) != 10 || done != 10 {
				b.Fatalf("items=%d done=%d", len(items), done)
			}
		}
	})
}

func BenchmarkRoomR2BuildWebhookPayload(b *testing.B) {
	r := r2BuildBenchRoom(100, 10)
	standings := r.sortedLeaderboardRaw()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if data, err := buildWebhookPayload(r.Code, r.Quiz.Title, standings); err != nil || len(data) == 0 {
			b.Fatalf("err=%v len=%d", err, len(data))
		}
	}
}

func TestRoomR2PlayerIDGenErrorsAndDeduplicationBounds(t *testing.T) {
	t.Run("generator_error_propagates", func(t *testing.T) {
		sentinel := errors.New("entropy failure")
		r := NewRoom("IDERR1", r2NewQuiz("ID Err", "speed", r2DefaultQuestions()))
		r.playerIDGen = func() (string, error) { return "", sentinel }
		if _, err := r.handleJoin("Alice"); !errors.Is(err, sentinel) {
			t.Fatalf("err = %v, want %v", err, sentinel)
		}
	})

	t.Run("exhaustion_across_blank_existing_and_kicked", func(t *testing.T) {
		r := NewRoom("IDERR2", r2NewQuiz("ID Exhaust", "speed", r2DefaultQuestions()))
		r2AddPlayer(r, "taken-id", "p1", "Existing", true)
		r.kickedIDs["kicked-id"] = struct{}{}
		calls := 0
		r.playerIDGen = func() (string, error) {
			calls++
			switch calls % 3 {
			case 0:
				return "   \t ", nil
			case 1:
				return "taken-id", nil
			default:
				return "kicked-id", nil
			}
		}
		if _, err := r.handleJoin("Bob"); !errors.Is(err, ErrPlayerIDExhausted) {
			t.Fatalf("err = %v, want ErrPlayerIDExhausted", err)
		}
		if calls != MaxPlayerIDRetries {
			t.Fatalf("calls = %d, want %d", calls, MaxPlayerIDRetries)
		}
	})

	t.Run("succeeds_on_final_retry", func(t *testing.T) {
		r := NewRoom("IDERR3", r2NewQuiz("ID Final", "speed", r2DefaultQuestions()))
		r.kickedIDs["dup"] = struct{}{}
		calls := 0
		r.playerIDGen = func() (string, error) {
			calls++
			if calls < MaxPlayerIDRetries {
				return "dup", nil
			}
			return "unique-final", nil
		}
		p, err := r.handleJoin("Carol")
		if err != nil || p.ID != "unique-final" || calls != MaxPlayerIDRetries {
			t.Fatalf("got=(%q,%d,%v)", p.ID, calls, err)
		}
	})

	t.Run("nickname_sanitization_and_unicode_dedup_cap", func(t *testing.T) {
		if got := sanitizeNickname("\u202e\u200b\x00\x1f  \t "); got != "" {
			t.Fatalf("got %q", got)
		}
		r := NewRoom("IDERR4", r2NewQuiz("Dedup Cap", "speed", r2DefaultQuestions()))
		sanitized := sanitizeNickname(strings.Repeat("é", maxNicknameRunes+10))
		if len([]rune(sanitized)) != maxNicknameRunes {
			t.Fatalf("runes = %d, want %d", len([]rune(sanitized)), maxNicknameRunes)
		}
		r2AddPlayer(r, "u1", "p1", sanitized, true)
		for n := 2; n <= 105; n++ {
			cand := r.deduplicateName(sanitized)
			if len([]rune(cand)) > maxNicknameRunes || !strings.HasSuffix(cand, " #"+strconv.Itoa(n)) {
				t.Fatalf("n=%d cand=%q", n, cand)
			}
			r2AddPlayer(r, fmt.Sprintf("u%d", n), fmt.Sprintf("p%d", n), cand, true)
		}
	})

	t.Run("offline_reclaim_tie_breaks_and_locked_cookie_guards", func(t *testing.T) {
		if !isBetterOfflineReclaim(&PlayerState{Score: 10}, nil) {
			t.Fatal("want candidate over nil")
		}
		if !isBetterOfflineReclaim(&PlayerState{Score: 20, Name: "Z", PublicID: "p9"}, &PlayerState{Score: 10, Name: "A", PublicID: "p1"}) {
			t.Fatal("want higher score")
		}
		if !isBetterOfflineReclaim(&PlayerState{Score: 10, Name: "Alpha", PublicID: "p9"}, &PlayerState{Score: 10, Name: "Beta", PublicID: "p1"}) {
			t.Fatal("want smaller name")
		}
		if !isBetterOfflineReclaim(&PlayerState{Score: 10, Name: "Same", PublicID: "p1"}, &PlayerState{Score: 10, Name: "Same", PublicID: "p2"}) {
			t.Fatal("want smaller publicID")
		}
		r := NewRoom("LOCKR2", r2NewQuiz("Locked Reclaim", "speed", r2DefaultQuestions()))
		p1 := r2AddPlayer(r, "cookie-ok", "p1", "Café", false)
		p1.Score = 500
		r.kickedIDs["cookie-kicked"] = struct{}{}
		r.Locked = true

		if got, reclaimed, err := r.handleJoinWithCookie("", "cookie-ok"); err != nil || !reclaimed || got.ID != "cookie-ok" {
			t.Fatalf("empty-name reclaim=(%s,%v,%v)", got.ID, reclaimed, err)
		}
		if got, reclaimed, err := r.handleJoinWithCookie("cafe", "cookie-ok"); err != nil || !reclaimed || got.ID != "cookie-ok" {
			t.Fatalf("folded reclaim=(%s,%v,%v)", got.ID, reclaimed, err)
		}
		if _, _, err := r.handleJoinWithCookie("Impostor", "cookie-ok"); !errors.Is(err, ErrRoomLocked) {
			t.Fatalf("mismatched cookie err = %v", err)
		}
		if _, _, err := r.handleJoinWithCookie("Other", "cookie-kicked"); !errors.Is(err, ErrRoomLocked) {
			t.Fatalf("kicked cookie err = %v", err)
		}
		if _, _, err := r.handleJoinWithCookie("  ", "unknown"); !errors.Is(err, ErrEmptyNickname) {
			t.Fatalf("empty nick err = %v", err)
		}
	})
}

func TestRoomR2InboundErrorPathsAndEdgeState(t *testing.T) {
	t.Run("host_next_all_revealed_and_practice_to_podium", func(t *testing.T) {
		r := NewRoom("NEXTR2", r2NewQuiz("HostNext", "speed", r2DefaultQuestions()))
		timer := r2NewStoppedTimer()
		defer timer.Stop()
		for i := range r.QuestionStatuses {
			r.QuestionStatuses[i] = QuestionRevealed
		}
		r.QIndex = 2
		r.Phase = PhaseLobby
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		if r.Phase != PhaseQuestionReveal || r.QIndex != 0 {
			t.Fatalf("got %s/%d", r.Phase, r.QIndex)
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
		if r.Phase != PhasePodium {
			t.Fatalf("got %s, want PODIUM", r.Phase)
		}
	})

	t.Run("host_start_timer_and_extend_timer_bounds", func(t *testing.T) {
		r := NewRoom("TIMRR2", r2NewQuiz("Timer", "speed", r2DefaultQuestions()))
		timer := r2NewStoppedTimer()
		defer timer.Stop()
		r.WaitForRead = true
		r.QIndex = 1
		r.startQuestion(timer, false)

		wrongIdx := 0
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrongIdx}, timer)
		if !r.Reading {
			t.Fatal("mismatched index ended reading")
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
		for range 4 {
			r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
		}
		if r.readingDuration != maxQuestionRemaining {
			t.Fatalf("readingDuration=%v", r.readingDuration)
		}
		rightIdx := 1
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &rightIdx}, timer)
		if r.Reading || r.QDeadline.IsZero() {
			t.Fatal("timer did not start")
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		for range 4 {
			r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
		}
		if !r.Paused || r.pausedRemaining != maxQuestionRemaining {
			t.Fatalf("paused=%v rem=%v", r.Paused, r.pausedRemaining)
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 300}, timer)
		if time.Until(r.QDeadline) > maxQuestionRemaining+time.Second {
			t.Fatalf("deadline exceeded cap")
		}
		stopTimer(timer)
	})

	t.Run("host_merge_goto_reopen_phase_lock_override", func(t *testing.T) {
		r := NewRoom("MRGR2", r2NewQuiz("Merge", "standard", r2DefaultQuestions()))
		timer := r2NewStoppedTimer()
		defer timer.Stop()
		src := r2AddPlayer(r, "src-id", "p1", "Src", true)
		dst := r2AddPlayer(r, "dst-id", "p2", "Dst", true)
		srcC1, srcC2, dstC := r2NewClient(src.ID, false, 4), r2NewClient(src.ID, false, 4), r2NewClient(dst.ID, false, 4)
		r.addClient(srcC1)
		r.addClient(srcC2)
		r.addClient(dstC)

		r.QuestionStatuses[1] = QuestionRevealed
		r.QuestionStatuses[2] = QuestionRevealed
		r.QuestionStatuses[3] = QuestionActive
		r.CompletedOrder = []int{1, 2}
		r.Phase = PhaseQuestionActive
		r.QIndex = 3
		r.QStart = time.Now().UTC().Add(-time.Second)
		r.QDeadline = time.Now().UTC().Add(time.Minute)
		src.Answers[1] = RoundAnswer{Choice: 2, Correct: true, Points: 1000, ResponseMs: 1000}
		dst.Answers[1] = RoundAnswer{Choice: 0, Correct: false, Points: 0, ResponseMs: 2000}
		src.Answers[2] = RoundAnswer{Choice: -1, Text: "nope", Correct: false, Points: 0, ResponseMs: 1000}
		dst.Answers[2] = RoundAnswer{Choice: -1, Text: "Paris", Correct: true, Points: 1000, ResponseMs: 1000}
		src.Answers[3] = RoundAnswer{Choice: -1, Text: "42", Correct: true, Points: 1000, ResponseMs: 1000}

		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: "p1", TargetPlayerID: "p1"}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: "p1", TargetPlayerID: "missing"}, timer)
		if _, ok := r.Players[src.ID]; !ok {
			t.Fatal("invalid merge deleted src")
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: "p1", TargetPlayerID: "p2"}, timer)
		if _, ok := r.Players[src.ID]; ok || r.Phase != PhaseQuestionReveal {
			t.Fatalf("post-merge srcExists=%v phase=%s", ok, r.Phase)
		}
		for i, ch := range []<-chan []byte{srcC1.SendCh, srcC2.SendCh} {
			if frames := r2DrainFrames(ch); len(frames) == 0 || !strings.Contains(string(frames[0]), `"merged"`) {
				t.Fatalf("srcC%d missing merged frame", i+1)
			}
		}
		if !dst.Answers[1].Correct || !dst.Answers[2].Correct || dst.Answers[3].Text != "42" {
			t.Fatalf("merged answers=%+v", dst.Answers)
		}

		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: -1}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 99}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 1}, timer)
		if r.QIndex != 1 || r.Phase != PhaseQuestionReveal {
			t.Fatalf("goto revealed=%s/%d", r.Phase, r.QIndex)
		}

		boolFalse := false
		r.handleInbound(InboundMsg{IsHost: false, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: "p2", Correct: &boolFalse}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: "p2", Correct: nil}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 0, TargetPlayerID: "p2", Correct: &boolFalse}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 99, TargetPlayerID: "p2", Correct: &boolFalse}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_OVERRIDE_ANSWER", QuestionIndex: 1, TargetPlayerID: "unknown", Correct: &boolFalse}, timer)
		if !dst.Answers[1].Correct {
			t.Fatal("guarded override mutated answer")
		}

		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: -1}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 99}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_REOPEN", QuestionIndex: 1}, timer)
		if _, exists := dst.Answers[1]; exists || slices.Contains(r.CompletedOrder, 1) {
			t.Fatal("reopen did not clear q1")
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: Phase("INVALID")}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium}, timer)
		if r.Phase != PhasePodium || r.QuestionStatuses[1] != QuestionUnplayed {
			t.Fatalf("phase=%s q1=%s", r.Phase, r.QuestionStatuses[1])
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}, timer)
		if !r.Locked {
			t.Fatal("want locked")
		}
		lockVal := false
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK", Locked: &lockVal}, timer)
		if r.Locked {
			t.Fatal("want unlocked")
		}
	})

	t.Run("player_answer_rejections_snapshot_and_multiplier", func(t *testing.T) {
		r := NewRoom("ANSR2", r2NewQuiz("Answer Rejections", "speed", r2DefaultQuestions()))
		timer := r2NewStoppedTimer()
		defer timer.Stop()
		p := r2AddPlayer(r, "p-id", "p1", "Tester", true)
		c := r2NewClient(p.ID, false, 16)
		r.addClient(c)

		lastAck := func() AnswerAckMsg {
			t.Helper()
			frames := r2DrainFrames(c.SendCh)
			if len(frames) == 0 {
				t.Fatal("missing ack")
			}
			var ack AnswerAckMsg
			if err := json.Unmarshal(frames[len(frames)-1], &ack); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			return ack
		}

		r.handleInbound(InboundMsg{IsHost: true, Type: "PLAYER_ANSWER", PlayerID: p.ID}, timer)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: "ghost"}, timer)
		if len(r2DrainFrames(c.SendCh)) != 0 {
			t.Fatal("unexpected frame")
		}

		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: 0}, timer)
		if ack := lastAck(); ack.Accepted || ack.Reason != "round_not_active" {
			t.Fatalf("ack=%+v", ack)
		}
		r.WaitForRead = true
		r.QIndex = 1
		r.startQuestion(timer, false)
		r2DrainFrames(c.SendCh)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 0, Choice: 0}, timer)
		if ack := lastAck(); ack.Reason != "wrong_question" {
			t.Fatalf("ack=%+v", ack)
		}
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: 0}, timer)
		if ack := lastAck(); ack.Reason != "reading" {
			t.Fatalf("ack=%+v", ack)
		}
		r.beginQuestionTimer(timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r2DrainFrames(c.SendCh)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: 0}, timer)
		if ack := lastAck(); ack.Reason != "paused" {
			t.Fatalf("ack=%+v", ack)
		}
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
		r2DrainFrames(c.SendCh)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: -1}, timer)
		if ack := lastAck(); ack.Reason != "invalid_choice" {
			t.Fatalf("ack=%+v", ack)
		}
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: 4}, timer)
		if ack := lastAck(); ack.Reason != "invalid_choice" {
			t.Fatalf("ack=%+v", ack)
		}
		r.QDeadline = time.Now().UTC().Add(-time.Second)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 1, Choice: 2}, timer)
		if ack := lastAck(); ack.Reason != "deadline_passed" {
			t.Fatalf("ack=%+v", ack)
		}

		r.WaitForRead = false
		r.QIndex = 2
		r.startQuestion(timer, false)
		r2DrainFrames(c.SendCh)
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 2, Text: "\u200b\x00\t "}, timer)
		if ack := lastAck(); ack.Reason != "empty_answer" {
			t.Fatalf("ack=%+v", ack)
		}
		r.handleInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: 2, Text: "\t\n\x00\u202e" + strings.Repeat("a", maxAnswerTextRunes+20) + "\xff"}, timer)
		var ack AnswerAckMsg
		if err := json.Unmarshal(r2DrainFrames(c.SendCh)[0], &ack); err != nil || !ack.Accepted || len([]rune(ack.Text)) != maxAnswerTextRunes {
			t.Fatalf("clamped ack=%+v err=%v", ack, err)
		}

		if _, err := r.buildQuestionSnapshot(-1); !errors.Is(err, ErrInvalidQuestion) {
			t.Fatalf("err=%v", err)
		}
		if _, err := r.buildQuestionSnapshot(99); !errors.Is(err, ErrInvalidQuestion) {
			t.Fatalf("err=%v", err)
		}
		if snap, err := r.buildQuestionSnapshot(2); err != nil || !snap.Revealed || snap.CorrectIndex != -1 || snap.CorrectAnswer != "Paris" {
			t.Fatalf("snap=%+v err=%v", snap, err)
		}
		if snap, err := r.buildQuestionSnapshot(1); err != nil || snap.Revealed || snap.CorrectIndex != -1 || snap.CorrectAnswer != "" {
			t.Fatalf("unrevealed snap=%+v err=%v", snap, err)
		}
		r.QuestionStatuses[1] = QuestionRevealed
		if snap, err := r.buildQuestionSnapshot(1); err != nil || !snap.Revealed || snap.CorrectIndex != 2 || snap.CorrectAnswer != "C" {
			t.Fatalf("revealed mcq=%+v err=%v", snap, err)
		}
		for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -2, 1} {
			if got := applyPointsMultiplier(1000, bad); got != 1000 {
				t.Fatalf("mult=%v got=%d", bad, got)
			}
		}
		if got := applyPointsMultiplier(333, 1.5); got != 500 {
			t.Fatalf("got=%d", got)
		}
		stopTimer(timer)
	})
}

func TestRoomR2WebhookErrorPathsNoNetwork(t *testing.T) {
	r := NewRoom("WHR2", r2NewQuiz("Webhook \"Quiz\"", "speed", r2DefaultQuestions()))
	standings := []PlayerState{
		{ID: "secret-internal-1", PublicID: "p1", Name: "Alice", Score: 1200, Streak: 2},
		{ID: "secret-internal-2", PublicID: "p2", Name: "Bob", Score: 1200, Streak: 1},
	}
	payload, err := buildWebhookPayload(r.Code, r.Quiz.Title, standings)
	if err != nil || strings.Contains(string(payload), "secret-internal") {
		t.Fatalf("payload=%s err=%v", payload, err)
	}
	if empty, err := buildWebhookPayload("WHR2", "Empty", nil); err != nil || !strings.Contains(string(empty), `"standings":[]`) {
		t.Fatalf("empty=%s err=%v", empty, err)
	}
	r.postWebhookSummaryWithClient(&http.Client{
		Transport: r2RoundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("transport invoked for invalid URL")
			return nil, nil
		}),
	}, "https://example.com/\x7fbad", r.Code, r.Quiz.Title, standings)

	var called atomic.Int32
	r.postWebhookSummaryWithClient(&http.Client{
		Transport: r2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			called.Add(1)
			if req.Header.Get("Content-Type") != "application/json" {
				t.Fatal("missing Content-Type")
			}
			return nil, errors.New("connection refused")
		}),
	}, "https://example.com/hook", r.Code, r.Quiz.Title, standings)
	if called.Load() != 1 {
		t.Fatalf("calls=%d", called.Load())
	}
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusOK} {
		r.postWebhookSummaryWithClient(&http.Client{
			Transport: r2RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("x", (64<<10)+1024))), Request: req}, nil
			}),
		}, "https://example.com/hook", r.Code, r.Quiz.Title, standings)
	}
}

func TestRoomR2SlowClientEvictionAndMultiConnErrorRace(t *testing.T) {
	r := NewRoom("CAPR2", r2NewQuiz("Caps", "standard", r2DefaultQuestions()))
	r.SetMaxPlayers(1)
	p1 := r2AddPlayer(r, "p1-id", "p1", "One", false)
	r.kickedIDs["kicked-id"] = struct{}{}

	unknown := r2NewClient("unknown", false, 2)
	r.handleRegister(unknown)
	if r.ConnectedCount() != 0 || unknown.Enqueue([]byte("x")) {
		t.Fatal("unknown player not closed cleanly")
	}
	kicked := r2NewClient("kicked-id", false, 2)
	r.handleRegister(kicked)
	if frames := r2DrainFrames(kicked.SendCh); len(frames) == 0 || !strings.Contains(string(frames[0]), `"KICKED"`) {
		t.Fatalf("kicked frames=%q", frames)
	}

	hostConns := make([]*ClientConn, MaxConnsPerHost+2)
	for i := range hostConns {
		hostConns[i] = r2NewClient("host", true, 8)
		r.handleRegister(hostConns[i])
	}
	if len(r.hostClients) != MaxConnsPerHost || hostConns[0].Enqueue([]byte("x")) || hostConns[1].Enqueue([]byte("x")) {
		t.Fatal("host cap eviction failed")
	}
	pConns := make([]*ClientConn, MaxConnsPerPlayer+2)
	for i := range pConns {
		pConns[i] = r2NewClient(p1.ID, false, 8)
		r.handleRegister(pConns[i])
	}
	if len(r.clientsByPlayer[p1.ID]) != MaxConnsPerPlayer || pConns[0].Enqueue([]byte("x")) || pConns[1].Enqueue([]byte("x")) {
		t.Fatal("player cap eviction failed")
	}
	before := r.ConnectedCount()
	r.handleRegister(pConns[len(pConns)-1])
	if r.ConnectedCount() != before {
		t.Fatal("same conn re-register changed count")
	}
	p2 := r2AddPlayer(r, "p2-id", "p2", "Two", false)
	extra := r2NewClient(p2.ID, false, 8)
	r.handleRegister(extra)
	if _, ok := r.Clients[extra.Conn]; ok || extra.Enqueue([]byte("x")) {
		t.Fatal("maxClients cap failed")
	}
	lastP1Conn := pConns[len(pConns)-1]
	repl := r2NewClient(p2.ID, false, 8)
	repl.Conn = lastP1Conn.Conn
	r.handleRegister(repl)
	if p1.Connected && !r.hasOtherConn(p1.ID) {
		t.Fatal("expected old player disconnected")
	}

	r.enterPodium()
	if _, err := r.handleJoin("Late"); !errors.Is(err, ErrRoomEnded) {
		t.Fatalf("err=%v", err)
	}
	if _, ok := r.handlePlayerSession(p1.ID); ok {
		t.Fatal("session on podium should be false")
	}
	if _, ok := r.handlePlayerSession("   "); ok {
		t.Fatal("empty session should be false")
	}
}

func TestRoomR2ConcurrentActorErrorPathsAndRPCRace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := NewRoom("RACER2", r2NewQuiz("Race", "speed", r2DefaultQuestions()))
	r.SetMaxPlayers(8)
	r.Start(ctx)

	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if _, _, err := r.JoinOrReclaimPlayer(cCtx, "Late", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if _, _, err := r.PlayerSession(cCtx, "x"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if err := r.ConfigureRoom(cCtx, nil, nil, "en"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.Info(cCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.Standings(cCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.QuestionSnapshot(cCtx, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}

	r.Register(r2NewClient("host", true, 1))
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if i%4 == 0 {
					_, _ = r.JoinPlayer(ctx, "\u200b\x00  ")
					continue
				}
				if p, err := r.JoinPlayer(ctx, fmt.Sprintf("P%d-%d", worker, i)); err == nil {
					_, _, _ = r.PlayerSession(ctx, p.ID)
					c := r2NewClient(p.ID, false, 1)
					r.Register(c)
					r.SendInbound(InboundMsg{PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: i % 5, Choice: (i % 6) - 1, Text: "42"})
					_ = c.DroppedFrames()
					r.Unregister(c)
				}
				_, _, _ = r.PlayerSession(ctx, "missing")
			}
		}(w)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		counts := []int{-5, 0, 1, 2, 99}
		for i := 0; i < 30; i++ {
			wait := i%2 == 0
			cnt := counts[i%len(counts)]
			_ = r.ConfigureRoom(ctx, &wait, &cnt, "en")
			_, _ = r.Info(ctx)
			_, _ = r.Standings(ctx)
			_, _ = r.QuestionSnapshot(ctx, (i%6)-1)
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: (i % 350) - 20})
			r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: i % 6})
		}
	}()
	wg.Wait()

	shared := r2NewClient("shared", false, 2)
	var cwg sync.WaitGroup
	for g := 0; g < 4; g++ {
		cwg.Add(1)
		go func(id int) {
			defer cwg.Done()
			for i := 0; i < 40; i++ {
				_ = shared.Enqueue([]byte(`{"type":"PING"}`))
				_ = shared.DroppedFrames()
				if id == 0 && i == 20 {
					shared.closeSend()
				}
			}
		}(g)
	}
	cwg.Wait()

	r.Stop()
	r.Stop()
	if r.Register(r2NewClient("post", false, 1)) || r.Unregister(r2NewClient("post", false, 1)) {
		t.Fatal("lifecycle after Stop returned true")
	}
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) || r.SendInbound(InboundMsg{Type: "PLAYER_ANSWER"}) {
		t.Fatal("SendInbound after Stop returned true")
	}
	if _, _, err := r.JoinOrReclaimPlayer(context.Background(), "After", ""); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
	if _, _, err := r.PlayerSession(context.Background(), "after"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
	if err := r.ConfigureRoom(context.Background(), nil, nil, "en"); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.Info(context.Background()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.Standings(context.Background()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
	if _, err := r.QuestionSnapshot(context.Background(), 0); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("err=%v", err)
	}
}
