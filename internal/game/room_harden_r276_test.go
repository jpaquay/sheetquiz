package game

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func newTestQuizR276(questionCount int) *sheets.QuizSpec {
	qs := make([]sheets.QuestionSpec, questionCount)
	for i := range qs {
		qs[i] = sheets.QuestionSpec{
			Index:        i,
			Prompt:       fmt.Sprintf("Prompt R276-%d", i+1),
			Type:         sheets.QuestionTypeMCQ,
			Options:      []string{"ChoiceA", "ChoiceB", "ChoiceC", "ChoiceD"},
			CorrectIndex: i % 4,
			TimeSec:      20,
		}
	}
	return &sheets.QuizSpec{
		Title:     "Hardening Quiz R276",
		Questions: qs,
	}
}

func makeFakeClientR276(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

func drainFramesR276(ch <-chan []byte) []map[string]any {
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

func TestRoomHardenR276MergeAndKickAutoRevealPauseReadingGuards(t *testing.T) {
	t.Parallel()

	t.Run("HOST_MERGE_PLAYER respects Paused and Reading then auto-reveals when active", func(t *testing.T) {
		r := NewRoom("R276AA", newTestQuizR276(2))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		src, _, err := r.handleJoinWithCookie("UnitSrc", "")
		if err != nil {
			t.Fatalf("join src: %v", err)
		}
		dst, _, err := r.handleJoinWithCookie("UnitDst", "")
		if err != nil {
			t.Fatalf("join dst: %v", err)
		}

		srcTab1 := makeFakeClientR276(src.ID, false, 16)
		srcTab2 := makeFakeClientR276(src.ID, false, 16)
		dstTab := makeFakeClientR276(dst.ID, false, 16)
		r.handleRegister(srcTab1)
		r.handleRegister(srcTab2)
		r.handleRegister(dstTab)

		r.startQuestion(timer, false)
		r.handleInbound(InboundMsg{
			Type:          "PLAYER_ANSWER",
			PlayerID:      dst.ID,
			QuestionIndex: 0,
			Choice:        0,
		}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("expected still active while src unanswered, got %s", r.Phase)
		}

		// Pause must block auto-reveal when src is merged out.
		r.Paused = true
		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_MERGE_PLAYER",
			SourcePlayerID: src.PublicID,
			TargetPlayerID: dst.PublicID,
		}, timer)
		if r.Phase != PhaseQuestionActive {
			t.Fatalf("merge while paused must not auto-reveal, got %s", r.Phase)
		}
		for i, ch := range []chan []byte{srcTab1.SendCh, srcTab2.SendCh} {
			foundMerged := false
			for _, f := range drainFramesR276(ch) {
				if f["type"] == "KICKED" && f["reason"] == "merged" {
					foundMerged = true
				}
			}
			if !foundMerged {
				t.Fatalf("src tab %d missing KICKED merged frame", i+1)
			}
			if _, open := <-ch; open {
				t.Fatalf("src tab %d SendCh expected closed after merge", i+1)
			}
		}

		// Reading must block auto-reveal on merge as well.
		r2 := NewRoom("R276AB", newTestQuizR276(2))
		timer2 := time.NewTimer(time.Hour)
		defer timer2.Stop()
		r2.WaitForRead = true
		s2, _, _ := r2.handleJoinWithCookie("UnitS2", "")
		d2, _, _ := r2.handleJoinWithCookie("UnitD2", "")
		r2.handleRegister(makeFakeClientR276(s2.ID, false, 8))
		r2.handleRegister(makeFakeClientR276(d2.ID, false, 8))
		r2.startQuestion(timer2, false)
		r2.Players[d2.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 100}
		r2.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_MERGE_PLAYER",
			SourcePlayerID: s2.ID,
			TargetPlayerID: d2.ID,
		}, timer2)
		if r2.Phase != PhaseQuestionActive || !r2.Reading {
			t.Fatalf("merge while reading must stay active+reading, got phase=%s reading=%v", r2.Phase, r2.Reading)
		}

		// Unpaused active merge of last unanswered player must trigger immediate reveal.
		r3 := NewRoom("R276AC", newTestQuizR276(2))
		timer3 := time.NewTimer(time.Hour)
		defer timer3.Stop()
		s3, _, _ := r3.handleJoinWithCookie("UnitS3", "")
		d3, _, _ := r3.handleJoinWithCookie("UnitD3", "")
		r3.handleRegister(makeFakeClientR276(s3.ID, false, 8))
		r3.handleRegister(makeFakeClientR276(d3.ID, false, 8))
		r3.startQuestion(timer3, false)
		r3.handleInbound(InboundMsg{
			Type:          "PLAYER_ANSWER",
			PlayerID:      d3.ID,
			QuestionIndex: 0,
			Choice:        1,
		}, timer3)
		r3.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_MERGE_PLAYER",
			SourcePlayerID: s3.ID,
			TargetPlayerID: d3.ID,
		}, timer3)
		if r3.Phase != PhaseQuestionReveal || r3.QuestionStatuses[0] != QuestionRevealed {
			t.Fatalf("unpaused merge of last unanswered player must reveal, got phase=%s status=%s", r3.Phase, r3.QuestionStatuses[0])
		}
	})

	t.Run("HOST_KICK by PublicID closes all tabs blocks session and respects pause", func(t *testing.T) {
		r := NewRoom("R276AD", newTestQuizR276(2))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		p1, _, _ := r.handleJoinWithCookie("UnitKick1", "")
		p2, _, _ := r.handleJoinWithCookie("UnitKick2", "")
		kTab1 := makeFakeClientR276(p1.ID, false, 16)
		kTab2 := makeFakeClientR276(p1.ID, false, 16)
		p2Tab := makeFakeClientR276(p2.ID, false, 16)
		r.handleRegister(kTab1)
		r.handleRegister(kTab2)
		r.handleRegister(p2Tab)

		r.startQuestion(timer, false)
		r.handleInbound(InboundMsg{
			Type:          "PLAYER_ANSWER",
			PlayerID:      p2.ID,
			QuestionIndex: 0,
			Choice:        0,
		}, timer)

		r.handleInbound(InboundMsg{
			IsHost:         true,
			Type:           "HOST_KICK",
			TargetPlayerID: p1.PublicID,
		}, timer)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("kick of last unanswered player must reveal, got %s", r.Phase)
		}
		if r.ConnectedCount() != 1 {
			t.Fatalf("ConnectedCount = %d, want 1", r.ConnectedCount())
		}
		if _, ok := r.handlePlayerSession(p1.ID); ok {
			t.Fatal("kicked player session must be rejected")
		}
		rejoinTab := makeFakeClientR276(p1.ID, false, 4)
		r.handleRegister(rejoinTab)
		foundKick := false
		for _, f := range drainFramesR276(rejoinTab.SendCh) {
			if f["type"] == "KICKED" && f["reason"] == "host_kick" {
				foundKick = true
			}
		}
		if !foundKick {
			t.Fatal("re-registering kicked player must emit KICKED frame")
		}
		if _, open := <-rejoinTab.SendCh; open {
			t.Fatal("re-registered kicked player SendCh must be closed")
		}

		// HOST_KICK while paused must not trigger reveal.
		rPaused := NewRoom("R276AE", newTestQuizR276(2))
		tPaused := time.NewTimer(time.Hour)
		defer tPaused.Stop()
		pa, _, _ := rPaused.handleJoinWithCookie("UnitPA", "")
		pb, _, _ := rPaused.handleJoinWithCookie("UnitPB", "")
		rPaused.handleRegister(makeFakeClientR276(pa.ID, false, 8))
		rPaused.handleRegister(makeFakeClientR276(pb.ID, false, 8))
		rPaused.startQuestion(tPaused, false)
		rPaused.handleInbound(InboundMsg{Type: "PLAYER_ANSWER", PlayerID: pb.ID, QuestionIndex: 0, Choice: 0}, tPaused)
		rPaused.Paused = true
		rPaused.handleInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: pa.PublicID}, tPaused)
		if rPaused.Phase != PhaseQuestionActive {
			t.Fatalf("kick while paused must not auto-reveal, got %s", rPaused.Phase)
		}
	})
}

func TestRoomHardenR276StartTimerAutoRevealPracticeRanksAndPodiumTieBreak(t *testing.T) {
	t.Parallel()

	t.Run("HOST_START_TIMER triggers reveal immediately if all connected answered", func(t *testing.T) {
		r := NewRoom("R276BA", newTestQuizR276(2))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		r.WaitForRead = true

		p1, _, _ := r.handleJoinWithCookie("UnitST", "")
		r.handleRegister(makeFakeClientR276(p1.ID, false, 16))
		r.startQuestion(timer, false)
		if !r.Reading {
			t.Fatal("expected Reading=true with WaitForRead")
		}

		// Simulate pre-existing answer (e.g. returned via HOST_GOTO to unrevealed question).
		r.Players[p1.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 500}

		wrong := 1
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &wrong}, timer)
		if r.Phase != PhaseQuestionActive || !r.Reading {
			t.Fatalf("mismatched HOST_START_TIMER must be ignored, got phase=%s reading=%v", r.Phase, r.Reading)
		}

		right := 0
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_START_TIMER", ExpectedQuestionIndex: &right}, timer)
		if r.Phase != PhaseQuestionReveal || r.Reading {
			t.Fatalf("matching HOST_START_TIMER with all answered must reveal, got phase=%s reading=%v", r.Phase, r.Reading)
		}
	})

	t.Run("practice question reveal resets prevRanks without corrupting scored round", func(t *testing.T) {
		quiz := newTestQuizR276(3)
		quiz.Questions[1].Practice = true
		r := NewRoom("R276BB", quiz)
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		pa, _, _ := r.handleJoinWithCookie("UnitRankA", "")
		pb, _, _ := r.handleJoinWithCookie("UnitRankB", "")
		r.handleRegister(makeFakeClientR276(pa.ID, false, 16))
		r.handleRegister(makeFakeClientR276(pb.ID, false, 16))

		// Reveal Q0 (scored): A beats B.
		r.QIndex = 0
		r.startQuestion(timer, false)
		r.Players[pa.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 1000}
		r.Players[pb.ID].Answers[0] = RoundAnswer{Choice: 1, Correct: false, Points: 0}
		r.transitionToReveal()

		// Reveal Q1 (practice): prevRanks must be cleared.
		r.QIndex = 1
		r.startQuestion(timer, false)
		r.transitionToReveal()
		if len(r.prevRanks) != 0 {
			t.Fatalf("practice reveal must clear prevRanks, got %v", r.prevRanks)
		}

		// Reveal Q2 (scored): prevRanks snapshots Q0 ranks (A=1, B=2) before Q2 points apply.
		r.QIndex = 2
		r.startQuestion(timer, false)
		r.Players[pa.ID].Answers[2] = RoundAnswer{Choice: 0, Correct: false, Points: 0}
		r.Players[pb.ID].Answers[2] = RoundAnswer{Choice: 2, Correct: true, Points: 2000}
		r.transitionToReveal()

		lb := r.sortedLeaderboardRaw()
		if len(lb) != 2 || lb[0].ID != pb.ID || lb[0].RankDelta != 1 || lb[1].ID != pa.ID || lb[1].RankDelta != -1 {
			t.Fatalf("unexpected rank deltas after practice round: %+v", lb)
		}
	})

	t.Run("computePodiumStats tie-breaks fastest and longest streak deterministically", func(t *testing.T) {
		r := NewRoom("R276BC", newTestQuizR276(3))
		r.CompletedOrder = []int{0, 1, 2}
		r.Players["id1"] = &PlayerState{
			ID: "id1", PublicID: "p2", Name: "UnitAlpha", Score: 1000,
			Answers: map[int]RoundAnswer{
				0: {Correct: true, ResponseMs: -50}, // clamped to 0 in average
				1: {Correct: true, ResponseMs: 200},
			},
		}
		r.Players["id2"] = &PlayerState{
			ID: "id2", PublicID: "p1", Name: "UnitAlpha", Score: 1000,
			Answers: map[int]RoundAnswer{
				0: {Correct: true, ResponseMs: 100},
				1: {Correct: true, ResponseMs: 100},
			},
		}
		// Same avg (100ms) and score (1000), fewer correct answers.
		r.Players["id3"] = &PlayerState{
			ID: "id3", PublicID: "p0", Name: "UnitAAA", Score: 1000,
			Answers: map[int]RoundAnswer{
				0: {Correct: true, ResponseMs: 100},
			},
		}

		stats := r.computePodiumStats()
		if stats.TotalQuestionsPlayed != 3 {
			t.Fatalf("TotalQuestionsPlayed = %d, want 3", stats.TotalQuestionsPlayed)
		}
		if stats.FastestPlayer == nil || stats.FastestPlayer.ID != "p1" || stats.FastestPlayer.AvgResponseMs != 100 {
			t.Fatalf("unexpected FastestPlayer: %+v", stats.FastestPlayer)
		}
		if stats.LongestStreakPlayer == nil || stats.LongestStreakPlayer.ID != "p1" || stats.LongestStreakPlayer.Streak != 2 {
			t.Fatalf("unexpected LongestStreakPlayer: %+v", stats.LongestStreakPlayer)
		}
	})
}

func TestRoomHardenR276SameConnSwapSlowAckEvictionAndLifecycleBounds(t *testing.T) {
	t.Parallel()

	t.Run("handleRegister replacing same conn with different player triggers reveal safely", func(t *testing.T) {
		r := NewRoom("R276CA", newTestQuizR276(1))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		pa, _, _ := r.handleJoinWithCookie("UnitSwapA", "")
		pb, _, _ := r.handleJoinWithCookie("UnitSwapB", "")
		sharedConn := new(websocket.Conn)
		cA := &ClientConn{ID: pa.ID, Conn: sharedConn, SendCh: make(chan []byte, 16)}
		cB := &ClientConn{ID: pb.ID, Conn: sharedConn, SendCh: make(chan []byte, 16)}

		r.handleRegister(cA)
		r.startQuestion(timer, false)
		r.Players[pb.ID].Answers[0] = RoundAnswer{Choice: 0, Correct: true, Points: 500}

		// Register B on A's exact *websocket.Conn pointer.
		r.handleRegister(cB)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("expected reveal after swapping unanswered A with answered B, got %s", r.Phase)
		}
		if r.Players[pa.ID].Connected || !r.Players[pb.ID].Connected {
			t.Fatalf("unexpected connected states: A=%v B=%v", r.Players[pa.ID].Connected, r.Players[pb.ID].Connected)
		}
		drainFramesR276(cA.SendCh)
		if _, open := <-cA.SendCh; open {
			t.Fatal("evicted player A SendCh must be closed")
		}
		foundRevealSync := false
		for _, f := range drainFramesR276(cB.SendCh) {
			if f["type"] == "STATE_SYNC" && f["phase"] == string(PhaseQuestionReveal) {
				foundRevealSync = true
			}
		}
		if !foundRevealSync {
			t.Fatal("player B missing reveal STATE_SYNC after same-conn swap")
		}
	})

	t.Run("sendPlayerAck evicts only full tab when healthy tab exists else disconnects", func(t *testing.T) {
		r := NewRoom("R276CB", newTestQuizR276(1))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		p1, _, _ := r.handleJoinWithCookie("UnitAck", "")
		slowTab := makeFakeClientR276(p1.ID, false, 4)
		fastTab := makeFakeClientR276(p1.ID, false, 8)
		r.handleRegister(slowTab)
		r.handleRegister(fastTab)
		// Drain register frames so slowTab is still registered, then fill buffer.
		drainFramesR276(slowTab.SendCh)
		for range cap(slowTab.SendCh) {
			slowTab.SendCh <- []byte(`{"fill":true}`)
		}

		r.sendPlayerAck(p1.ID, true, 0, 1, "", "")
		if !r.Players[p1.ID].Connected {
			t.Fatal("player with second healthy tab must remain connected")
		}
		if slowTab.DroppedFrames() != 1 {
			t.Fatalf("expected 1 dropped frame on slowTab, got %d", slowTab.DroppedFrames())
		}
		if _, ok := r.Clients[slowTab.Conn]; ok {
			t.Fatal("slowTab should have been evicted")
		}
		if _, ok := r.Clients[fastTab.Conn]; !ok {
			t.Fatal("fastTab should remain registered")
		}
	})

	t.Run("SetMaxPlayers clamps and unstarted channel saturation returns false", func(t *testing.T) {
		r := NewRoom("R276CC", newTestQuizR276(1))
		r.SetMaxPlayers(0)
		r.SetMaxPlayers(-10)
		if r.maxPlayersLimit() != DefaultMaxPlayers {
			t.Fatalf("non-positive SetMaxPlayers changed limit to %d", r.maxPlayersLimit())
		}
		r.SetMaxPlayers(math.MaxInt32)
		wantCap := math.MaxInt32 / (MaxConnsPerPlayer + 1)
		if r.maxPlayersLimit() != wantCap {
			t.Fatalf("SetMaxPlayers(MaxInt32) = %d, want %d", r.maxPlayersLimit(), wantCap)
		}
		if r.Register(nil) || r.Unregister(nil) {
			t.Fatal("nil Register/Unregister must return false")
		}

		// Fill unstarted lifecycleCh, hostInboundCh, playerInboundCh.
		c := makeFakeClientR276("u1", false, 1)
		for range cap(r.lifecycleCh) {
			if !r.Register(c) {
				t.Fatal("expected lifecycleCh accept before full")
			}
		}
		if r.Register(c) {
			t.Fatal("expected unstarted full lifecycleCh to return false")
		}
		for range cap(r.hostInboundCh) {
			if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
				t.Fatal("expected hostInboundCh accept before full")
			}
		}
		if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
			t.Fatal("expected unstarted full hostInboundCh to return false")
		}
		for range cap(r.playerInboundCh) {
			if !r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
				t.Fatal("expected playerInboundCh accept before full")
			}
		}
		if r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
			t.Fatal("expected full playerInboundCh to return false")
		}
	})
}

func TestRoomHardenR276ConcurrentMergeKickSwapAndStandingsRace(t *testing.T) {
	t.Parallel()

	r := NewRoom("R276DD", newTestQuizR276(4))
	r.Start(t.Context())
	r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})

	var (
		mu  sync.Mutex
		ids []string
	)
	for i := range 8 {
		p, _, err := r.JoinOrReclaimPlayer(t.Context(), fmt.Sprintf("UnitR276-%d", i), "")
		if err != nil {
			t.Fatalf("seed join %d: %v", i, err)
		}
		ids = append(ids, p.ID)
		r.Register(makeFakeClientR276(p.ID, false, 16))
	}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			ctx := t.Context()
			for i := range 20 {
				p, _, err := r.JoinOrReclaimPlayer(ctx, fmt.Sprintf("Worker%d-%d", gid, i), "")
				if err == nil {
					mu.Lock()
					ids = append(ids, p.ID)
					mu.Unlock()
					c := makeFakeClientR276(p.ID, false, 8)
					r.Register(c)
					r.SendInbound(InboundMsg{Type: "PLAYER_ANSWER", PlayerID: p.ID, QuestionIndex: i % 4, Choice: i % 4})
					r.Unregister(c)
				}
				_, _ = r.Standings(ctx)
				_, _ = r.Info(ctx)
				_, _ = r.QuestionSnapshot(ctx, i%4)
				if i%5 == 0 {
					mu.Lock()
					var a, b string
					if len(ids) >= 2 {
						a = ids[i%len(ids)]
						b = ids[(i+1)%len(ids)]
					}
					mu.Unlock()
					if a != "" && b != "" {
						r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_MERGE_PLAYER", SourcePlayerID: a, TargetPlayerID: b})
					}
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 5})
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_KICK", TargetPlayerID: a})
				}
			}
		}(g)
	}
	wg.Wait()

	r.Stop()
	if r.ConnectedCount() != 0 {
		t.Fatalf("ConnectedCount after Stop = %d, want 0", r.ConnectedCount())
	}
	if _, err := r.Standings(t.Context()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Standings after Stop err = %v, want ErrRoomClosed", err)
	}
	if _, err := r.Info(t.Context()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Info after Stop err = %v, want ErrRoomClosed", err)
	}
	if r.Register(makeFakeClientR276("late", false, 1)) {
		t.Fatal("Register after Stop must return false")
	}
}
