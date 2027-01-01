package game

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestRoomHardenR76ClientConnEnqueueAndCloseBoundaries(t *testing.T) {
	cases := []struct {
		name        string
		conn        *ClientConn
		preClose    bool
		enqueues    int
		drainAfter  int
		extraEnq    int
		wantQueued  int
		wantDropped uint64
	}{
		{
			name:        "nil_conn",
			conn:        nil,
			enqueues:    3,
			wantQueued:  0,
			wantDropped: 0,
		},
		{
			name:        "nil_send_channel",
			conn:        &ClientConn{ID: "player-nil-ch"},
			enqueues:    3,
			wantQueued:  0,
			wantDropped: 0,
		},
		{
			name:        "fill_to_cap_then_drop_exact",
			conn:        &ClientConn{ID: "player-cap", SendCh: make(chan []byte, 2)},
			enqueues:    5,
			wantQueued:  2,
			wantDropped: 3,
		},
		{
			name:        "drain_one_recovers_enqueue",
			conn:        &ClientConn{ID: "player-drain", SendCh: make(chan []byte, 2)},
			enqueues:    4,
			drainAfter:  1,
			extraEnq:    2,
			wantQueued:  3,
			wantDropped: 3,
		},
		{
			name:        "closed_does_not_increment_dropped",
			conn:        &ClientConn{ID: "player-closed", SendCh: make(chan []byte, 2)},
			preClose:    true,
			enqueues:    4,
			wantQueued:  0,
			wantDropped: 0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.preClose {
				tc.conn.closeSend()
				tc.conn.closeSend() // idempotent
			}
			queued := 0
			for range tc.enqueues {
				if tc.conn.Enqueue([]byte(`{"type":"PING"}`)) {
					queued++
				}
			}
			for range tc.drainAfter {
				<-tc.conn.SendCh
			}
			for range tc.extraEnq {
				if tc.conn.Enqueue([]byte(`{"type":"PONG"}`)) {
					queued++
				}
			}
			if queued != tc.wantQueued {
				t.Fatalf("queued = %d, want %d", queued, tc.wantQueued)
			}
			if got := tc.conn.DroppedFrames(); got != tc.wantDropped {
				t.Fatalf("DroppedFrames() = %d, want %d", got, tc.wantDropped)
			}
			tc.conn.closeSend()
		})
	}
}

func TestRoomHardenR76NewRoomAndSetMaxPlayersTable(t *testing.T) {
	srcQuestions := []sheets.QuestionSpec{
		{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		{Index: 1, Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"C", "D"}, CorrectIndex: 1, TimeSec: 15},
	}
	quiz := &sheets.QuizSpec{
		SheetID:   "sheet-r76",
		Title:     "Quiz R76",
		Questions: srcQuestions,
	}

	r := NewRoom("R76RM2", quiz)
	if r.Phase != PhaseLobby {
		t.Fatalf("Phase = %s, want %s", r.Phase, PhaseLobby)
	}
	if len(r.QuestionStatuses) != 2 || r.QuestionStatuses[0] != QuestionUnplayed || r.QuestionStatuses[1] != QuestionUnplayed {
		t.Fatalf("unexpected QuestionStatuses: %+v", r.QuestionStatuses)
	}
	if r.maxPlayersLimit() != DefaultMaxPlayers {
		t.Fatalf("maxPlayersLimit() = %d, want %d", r.maxPlayersLimit(), DefaultMaxPlayers)
	}
	if r.ConnectedCount() != 0 {
		t.Fatalf("ConnectedCount() = %d, want 0", r.ConnectedCount())
	}
	if r.LastActivity().IsZero() {
		t.Fatal("LastActivity() must be non-zero")
	}

	// Mutating quiz.Questions slice elements must not overwrite cloned BaseQuestions.
	quiz.Questions[0].Prompt = "MUTATED"
	if r.BaseQuestions[0].Prompt != "Q0" {
		t.Fatalf("BaseQuestions[0].Prompt = %q, want %q", r.BaseQuestions[0].Prompt, "Q0")
	}

	const maxSafePlayers = math.MaxInt32 / (MaxConnsPerPlayer + 1)
	maxCases := []struct {
		name  string
		limit int
		want  int
	}{
		{"zero_ignored", 0, DefaultMaxPlayers},
		{"negative_ignored", -5, DefaultMaxPlayers},
		{"valid_override", 42, 42},
		{"zero_preserves_override", 0, 42},
		{"overflow_clamped", math.MaxInt, maxSafePlayers},
	}
	for _, tc := range maxCases {
		t.Run("max_players_"+tc.name, func(t *testing.T) {
			r.SetMaxPlayers(tc.limit)
			if got := r.maxPlayersLimit(); got != tc.want {
				t.Fatalf("maxPlayersLimit() = %d, want %d", got, tc.want)
			}
		})
	}

	// Nil Register/Unregister return false without panic.
	if r.Register(nil) || r.Unregister(nil) {
		t.Fatal("Register(nil)/Unregister(nil) must return false")
	}
}

func TestRoomHardenR76HelpersAndLifecycleBoundaries(t *testing.T) {
	durCases := []struct {
		in   int
		want time.Duration
	}{
		{-10, 15 * time.Second},
		{0, 15 * time.Second},
		{20, 20 * time.Second},
		{math.MaxInt, time.Duration(math.MaxInt64/int64(time.Second)) * time.Second},
	}
	for _, tc := range durCases {
		if got := questionDuration(tc.in); got != tc.want {
			t.Fatalf("questionDuration(%d) = %v, want %v", tc.in, got, tc.want)
		}
	}

	multCases := []struct {
		name string
		pts  int
		mult float64
		want int
	}{
		{"nan_noop", 500, math.NaN(), 500},
		{"pos_inf_noop", 500, math.Inf(1), 500},
		{"neg_inf_noop", 500, math.Inf(-1), 500},
		{"zero_noop", 500, 0, 500},
		{"negative_noop", 500, -2.0, 500},
		{"identity_noop", 500, 1.0, 500},
		{"double_points", 500, 2.0, 1000},
		{"overflow_clamped_to_pts", 1000, 1e12, 1000},
	}
	for _, tc := range multCases {
		t.Run("mult_"+tc.name, func(t *testing.T) {
			if got := applyPointsMultiplier(tc.pts, tc.mult); got != tc.want {
				t.Fatalf("applyPointsMultiplier(%d, %v) = %d, want %d", tc.pts, tc.mult, got, tc.want)
			}
		})
	}

	// Start idempotency, Stop safety, and post-stop rejections.
	r := NewRoom("R76LC2", &sheets.QuizSpec{
		SheetID:   "sheet-r76-lc",
		Title:     "Lifecycle R76",
		Questions: []sheets.QuestionSpec{{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q", Options: []string{"A", "B"}, TimeSec: 10}},
	})
	// Stop before Start must be a safe no-op.
	r.Stop()

	r.Start(context.Background())
	r.Start(context.Background()) // idempotent

	c := &ClientConn{ID: "player-lc", SendCh: make(chan []byte, 4)}
	if !r.Register(c) {
		t.Fatal("expected Register to succeed on running room")
	}
	if !r.Unregister(c) {
		t.Fatal("expected Unregister to succeed on running room")
	}

	// Canceled context must fail immediately on JoinOrReclaimPlayer.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := r.JoinOrReclaimPlayer(canceledCtx, "player-a", ""); err != context.Canceled {
		t.Fatalf("JoinOrReclaimPlayer(canceled) err = %v, want context.Canceled", err)
	}

	r.Stop()
	r.Stop() // idempotent

	if r.Register(c) || r.Unregister(c) {
		t.Fatal("Register/Unregister must return false after Stop")
	}
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("SendInbound(host) must return false after Stop")
	}
	if r.SendInbound(InboundMsg{PlayerID: "p", Type: "PLAYER_ANSWER"}) {
		t.Fatal("SendInbound(player) must return false after Stop")
	}
	if _, _, err := r.JoinOrReclaimPlayer(context.Background(), "player-a", ""); err != ErrRoomClosed {
		t.Fatalf("JoinOrReclaimPlayer after Stop err = %v, want ErrRoomClosed", err)
	}
}

func TestRoomHardenR76ConcurrentEnqueueCloseAndMetricsRace(t *testing.T) {
	c := &ClientConn{
		ID:     "player-race-r76",
		SendCh: make(chan []byte, 3),
	}

	var wg sync.WaitGroup
	stopDrain := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopDrain:
				return
			case _, ok := <-c.SendCh:
				if !ok {
					return
				}
			}
		}
	}()

	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 80 {
				_ = c.Enqueue([]byte(`{"type":"STATE_SYNC"}`))
				_ = c.DroppedFrames()
			}
		}()
	}

	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.closeSend()
		}()
	}

	time.Sleep(time.Millisecond)
	close(stopDrain)
	wg.Wait()

	if c.Enqueue([]byte(`{"type":"AFTER"}`)) {
		t.Fatal("Enqueue after concurrent closeSend must return false")
	}
}
