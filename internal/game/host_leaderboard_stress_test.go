package game

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestHostSessionLifecycleConfigGuardAndMaxPlayersClamp(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Lifecycle Guard Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Scored Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Scored Q1",
				Options:      []string{"C", "D"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
		},
	}

	r := NewRoom("HLC123", quiz)

	// SetMaxPlayers must ignore non-positive values and clamp values that would overflow int32 math.
	r.SetMaxPlayers(0)
	if got := r.maxPlayersLimit(); got != DefaultMaxPlayers {
		t.Fatalf("maxPlayersLimit after 0 = %d, want %d", got, DefaultMaxPlayers)
	}
	r.SetMaxPlayers(-5)
	if got := r.maxPlayersLimit(); got != DefaultMaxPlayers {
		t.Fatalf("maxPlayersLimit after -5 = %d, want %d", got, DefaultMaxPlayers)
	}
	r.SetMaxPlayers(math.MaxInt)
	const wantMax = math.MaxInt32 / (MaxConnsPerPlayer + 1)
	if got := r.maxPlayersLimit(); got != wantMax {
		t.Fatalf("maxPlayersLimit after MaxInt = %d, want %d", got, wantMax)
	}
	if r.maxPlayersLimit()*MaxConnsPerPlayer+MaxConnsPerHost <= 0 {
		t.Fatalf("maxClients overflowed after SetMaxPlayers(MaxInt)")
	}
	r.SetMaxPlayers(DefaultMaxPlayers)

	// In fresh lobby with no answers, configuring practice questions succeeds.
	one := 1
	if err := r.ConfigureRoom(context.Background(), nil, &one, "en"); err != nil {
		t.Fatalf("ConfigureRoom(1) in idle lobby: %v", err)
	}
	if r.PracticeCount != 1 || len(r.Quiz.Questions) != 3 {
		t.Fatalf("expected 1 practice question + 2 scored, got practice=%d total=%d", r.PracticeCount, len(r.Quiz.Questions))
	}

	// Reset to 0 practice questions, start Q0, record an answer, return to lobby before reveal.
	zero := 0
	if err := r.ConfigureRoom(context.Background(), nil, &zero, "en"); err != nil {
		t.Fatalf("ConfigureRoom(0) in idle lobby: %v", err)
	}
	if r.PracticeCount != 0 || len(r.Quiz.Questions) != 2 {
		t.Fatalf("expected 0 practice questions, got practice=%d total=%d", r.PracticeCount, len(r.Quiz.Questions))
	}

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	p, err := r.handleJoin("Alice")
	if err != nil {
		t.Fatalf("handleJoin: %v", err)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_GOTO", QuestionIndex: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: p.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if len(r.Players[p.ID].Answers) != 1 {
		t.Fatalf("expected 1 recorded answer on Q0, got %d", len(r.Players[p.ID].Answers))
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhaseLobby}, timer)
	if r.Phase != PhaseLobby || len(r.CompletedOrder) != 0 {
		t.Fatalf("expected LOBBY with empty CompletedOrder, got phase=%s completed=%v", r.Phase, r.CompletedOrder)
	}

	// Practice count change must NOT shift question indices underneath existing p.Answers.
	two := 2
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", PracticeCount: &two, Lang: "en"}, timer)
	if r.PracticeCount != 0 || len(r.Quiz.Questions) != 2 {
		t.Fatalf("practice_count mutated questions while answers existed: practice=%d total=%d", r.PracticeCount, len(r.Quiz.Questions))
	}
	if r.Quiz.Questions[0].Prompt != "Scored Q0" || r.Quiz.Questions[0].Practice {
		t.Fatalf("Q0 was unexpectedly shifted: %+v", r.Quiz.Questions[0])
	}
	if _, ok := r.Players[p.ID].Answers[0]; !ok {
		t.Fatalf("existing Q0 answer was lost")
	}
	// Non-structural config (wait_for_read) must still update cleanly.
	wfr := true
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_CONFIG", WaitForRead: &wfr, PracticeCount: &two, Lang: "en"}, timer)
	if !r.WaitForRead {
		t.Fatalf("expected WaitForRead=true to apply even when practice_count is guarded")
	}
}

func TestLeaderboardTieBreakConsistencyAcrossRevealOverrideAndMerge(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:          "Tie-Break Lifecycle",
		DefaultTimeSec: 15,
		ScoringMode:    "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q0",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
			{
				Index:        1,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Q1",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}

	r := NewRoom("TBL123", quiz)
	// Join order intentionally creates non-sorted initial order; force identical scores and names.
	zoe, err := r.handleJoin("Zoe")
	if err != nil {
		t.Fatalf("join Zoe: %v", err)
	}
	alice1, err := r.handleJoin("Alpha")
	if err != nil {
		t.Fatalf("join Alpha 1: %v", err)
	}
	alice2, err := r.handleJoin("Beta")
	if err != nil {
		t.Fatalf("join Beta: %v", err)
	}
	// Force same display name with distinct PublicIDs ("p3" vs "p2").
	r.Players[alice2.ID].Name = "Alpha"

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	stopTimer(timer)

	// Q0: all three answer correctly with identical response time.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	now := time.Now().UTC()
	for _, id := range []string{zoe.ID, alice1.ID, alice2.ID} {
		r.Players[id].Answers[0] = RoundAnswer{
			Choice:     0,
			Correct:    true,
			Points:     1000,
			ResponseMs: 300,
			AnsweredAt: now,
		}
	}
	r.transitionToReveal()

	lb := r.publicLeaderboard(r.sortedLeaderboardRaw())
	wantQ0Order := []string{alice1.PublicID, alice2.PublicID, zoe.PublicID}
	for i, wantID := range wantQ0Order {
		if lb[i].ID != wantID {
			t.Fatalf("Q0 reveal rank %d ID=%s, want %s (full=%+v)", i+1, lb[i].ID, wantID, lb)
		}
	}
	if qs := r.computeQuestionStats(0); qs == nil || qs.FastestCorrect == nil || qs.FastestCorrect.ID != alice1.PublicID {
		t.Fatalf("Q0 FastestCorrect=%+v, want %s", qs, alice1.PublicID)
	}

	// Host overrides alice1 Q0 to wrong -> alice2 rises to #1, zoe rises to #2, alice1 drops to #3.
	f := false
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_OVERRIDE_ANSWER",
		QuestionIndex:  0,
		TargetPlayerID: alice1.PublicID,
		Correct:        &f,
	}, timer)
	lb = r.publicLeaderboard(r.sortedLeaderboardRaw())
	if lb[0].ID != alice2.PublicID || lb[1].ID != zoe.PublicID || lb[2].ID != alice1.PublicID {
		t.Fatalf("after override order=%v, want [%s %s %s]", []string{lb[0].ID, lb[1].ID, lb[2].ID}, alice2.PublicID, zoe.PublicID, alice1.PublicID)
	}

	// Host enters Q1: alice1 answers correctly, alice2 wrong, zoe wrong.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // LEADERBOARD
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // Q1 ACTIVE
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: alice1.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 0}, timer)
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: alice2.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	r.handleInbound(InboundMsg{IsHost: false, PlayerID: zoe.ID, Type: "PLAYER_ANSWER", QuestionIndex: 1, Choice: 1}, timer)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // Q1 REVEAL

	// All three now have score 1000 again; alice1 must reclaim #1 deterministically via PublicID ("p2" < "p3") and RankDelta=+2.
	lb = r.publicLeaderboard(r.sortedLeaderboardRaw())
	if lb[0].ID != alice1.PublicID || lb[0].RankDelta != 2 {
		t.Fatalf("after Q1 tie rank 1=%+v, want ID=%s RankDelta=2", lb[0], alice1.PublicID)
	}
	if lb[1].ID != alice2.PublicID || lb[1].RankDelta != -1 {
		t.Fatalf("after Q1 tie rank 2=%+v, want ID=%s RankDelta=-1", lb[1], alice2.PublicID)
	}
	if lb[2].ID != zoe.PublicID || lb[2].RankDelta != -1 {
		t.Fatalf("after Q1 tie rank 3=%+v, want ID=%s RankDelta=-1", lb[2], zoe.PublicID)
	}

	// Merge alice2 into alice1: combined answers yield Q0=correct (from alice2) and Q1=correct (from alice1) => streak 2 => 2100 pts!
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: alice2.PublicID,
		TargetPlayerID: alice1.PublicID,
	}, timer)
	if _, exists := r.Players[alice2.ID]; exists {
		t.Fatalf("merged source player should be removed")
	}
	if _, kicked := r.kickedIDs[alice2.ID]; !kicked {
		t.Fatalf("merged source player should be marked kicked")
	}
	if got := r.Players[alice1.ID]; got.Score != 2100 || got.Streak != 2 {
		t.Fatalf("merged target score=%d streak=%d, want score=2100 streak=2", got.Score, got.Streak)
	}

	// Enter PODIUM and verify peer-redacted standings & podium stats determinism.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PHASE", Phase: PhasePodium}, timer)
	podiumLB := r.publicLeaderboard(r.sortedLeaderboardRaw())
	if len(podiumLB) != 2 || podiumLB[0].ID != alice1.PublicID || podiumLB[1].ID != zoe.PublicID {
		t.Fatalf("unexpected podium leaderboard: %+v", podiumLB)
	}
	for _, entry := range podiumLB {
		if entry.ID == alice1.ID || entry.ID == zoe.ID || entry.Answers != nil {
			t.Fatalf("podium leaderboard leaked internal ID or Answers: %+v", entry)
		}
	}
	ps := r.computePodiumStats()
	if ps == nil || ps.TotalQuestionsPlayed != 2 || ps.LongestStreakPlayer == nil || ps.LongestStreakPlayer.ID != alice1.PublicID || ps.LongestStreakPlayer.Streak != 2 {
		t.Fatalf("unexpected podium stats after merge: %+v", ps)
	}
}

func TestRoomConcurrentJoinLeaveStressBounds(t *testing.T) {
	const (
		maxPlayers  = 12
		joinWorkers = 24
	)
	quiz := &sheets.QuizSpec{
		Title:          "Stress Bounds Quiz",
		DefaultTimeSec: 15,
		ScoringMode:    "speed",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	r := NewRoom("STR999", quiz)
	r.SetMaxPlayers(maxPlayers)
	r.Start(ctx)

	var (
		joinedCount atomic.Int32
		fullCount   atomic.Int32
		playersMu   sync.Mutex
		players     []PlayerState
		wg          sync.WaitGroup
	)

	// 1. Race joinWorkers concurrent joins against maxPlayers cap.
	for i := 0; i < joinWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := r.JoinPlayer(ctx, fmt.Sprintf("Runner%02d", idx))
			if err == nil {
				joinedCount.Add(1)
				playersMu.Lock()
				players = append(players, p)
				playersMu.Unlock()
				return
			}
			if errors.Is(err, ErrRoomFull) {
				fullCount.Add(1)
				return
			}
			t.Errorf("unexpected JoinPlayer error: %v", err)
		}(i)
	}
	wg.Wait()

	if joinedCount.Load() != maxPlayers {
		t.Fatalf("joinedCount=%d, want %d (fullCount=%d)", joinedCount.Load(), maxPlayers, fullCount.Load())
	}
	if fullCount.Load() != joinWorkers-maxPlayers {
		t.Fatalf("fullCount=%d, want %d", fullCount.Load(), joinWorkers-maxPlayers)
	}

	info, err := r.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.PlayerCount != maxPlayers {
		t.Fatalf("Info.PlayerCount=%d, want %d", info.PlayerCount, maxPlayers)
	}

	// 2. Concurrent multi-tab host + player registrations exceeding per-host & per-player caps,
	//    interleaved with Standings() reads and unregistrations.
	maxTotalClients := maxPlayers*MaxConnsPerPlayer + MaxConnsPerHost
	var allConnsMu sync.Mutex
	var allConns []*ClientConn

	newConn := func(id string, isHost bool, bufSize int) *ClientConn {
		return &ClientConn{
			ID:     id,
			IsHost: isHost,
			Conn:   new(websocket.Conn),
			SendCh: make(chan []byte, bufSize),
		}
	}

	var maxObserved atomic.Int32
	recordMax := func() {
		cur := int32(r.ConnectedCount())
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				return
			}
		}
	}

	// Burst host connections (> MaxConnsPerHost).
	for i := 0; i < MaxConnsPerHost+4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := newConn("host", true, 32)
			allConnsMu.Lock()
			allConns = append(allConns, c)
			allConnsMu.Unlock()
			if !r.Register(c) {
				t.Errorf("host Register failed")
			}
			recordMax()
		}()
	}

	// Burst player connections (> MaxConnsPerPlayer per player) plus concurrent churn.
	for _, p := range players {
		for tab := 0; tab < MaxConnsPerPlayer+2; tab++ {
			wg.Add(1)
			go func(playerID string, tabIdx int) {
				defer wg.Done()
				// Mix in a few tiny-buffer slow clients to exercise eviction under load.
				bufSize := 32
				if tabIdx == 0 {
					bufSize = 1
				}
				c := newConn(playerID, false, bufSize)
				allConnsMu.Lock()
				allConns = append(allConns, c)
				allConnsMu.Unlock()
				if !r.Register(c) {
					t.Errorf("player %s Register failed", playerID)
					return
				}
				recordMax()
				if tabIdx%2 == 0 {
					_, _ = r.Standings(ctx)
				}
			}(p.ID, tab)
		}
	}
	wg.Wait()

	// Synchronize actor queue via Info() before checking connection caps.
	if _, err := r.Info(ctx); err != nil {
		t.Fatalf("Info after registration burst: %v", err)
	}
	if got := maxObserved.Load(); got > int32(maxTotalClients) {
		t.Fatalf("observed ConnectedCount=%d exceeded maxTotalClients=%d", got, maxTotalClients)
	}
	if got := r.ConnectedCount(); got > maxTotalClients {
		t.Fatalf("final ConnectedCount=%d exceeded maxTotalClients=%d", got, maxTotalClients)
	}

	// 3. Unregister every created client concurrently and assert clean convergence to 0.
	for _, c := range allConns {
		wg.Add(1)
		go func(cc *ClientConn) {
			defer wg.Done()
			r.Unregister(cc)
		}(c)
	}
	wg.Wait()

	if _, err := r.Info(ctx); err != nil {
		t.Fatalf("Info after unregister burst: %v", err)
	}
	if got := r.ConnectedCount(); got != 0 {
		t.Fatalf("ConnectedCount after all unregistrations = %d, want 0", got)
	}

	// Clean actor shutdown must release all remaining waiters.
	r.Stop()
	if _, err := r.Info(ctx); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Info after Stop = %v, want ErrRoomClosed", err)
	}
}
