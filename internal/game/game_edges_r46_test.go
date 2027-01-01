package game

import (
	"context"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestGameEdgesR46RoomRPCNilAndMidFlightCancel(t *testing.T) {
	t.Run("nil_context_running_and_stopped_room", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		r := NewRoom("R46NIL", quiz)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r.Start(ctx)

		var wg sync.WaitGroup
		errCh := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				p, _, err := r.JoinOrReclaimPlayer(nil, "Player", "")
				if err != nil {
					errCh <- err
					return
				}
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				if _, ok, err := r.PlayerSession(nil, p.ID); err != nil || !ok {
					errCh <- errors.New("expected valid session with nil ctx")
					return
				}
				waitForRead := idx%2 == 0
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				if err := r.ConfigureRoom(nil, &waitForRead, nil, "en"); err != nil {
					errCh <- err
					return
				}
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				if info, err := r.Info(nil); err != nil || info.RoomCode != "R46NIL" {
					errCh <- errors.New("unexpected room info with nil ctx")
					return
				}
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				if _, err := r.Standings(nil); err != nil {
					errCh <- err
					return
				}
				//nolint:staticcheck // intentionally testing nil-ctx hardening
				if _, err := r.QuestionSnapshot(nil, 0); err != nil {
					errCh <- err
					return
				}
				errCh <- nil
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatalf("concurrent nil-ctx RPC failed: %v", err)
			}
		}

		r.Stop()

		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if _, _, err := r.JoinOrReclaimPlayer(nil, "Late", ""); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("JoinOrReclaimPlayer(nil) after stop = %v, want ErrRoomClosed", err)
		}
		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if _, _, err := r.PlayerSession(nil, "id"); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("PlayerSession(nil) after stop = %v, want ErrRoomClosed", err)
		}
		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if err := r.ConfigureRoom(nil, nil, nil, "en"); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("ConfigureRoom(nil) after stop = %v, want ErrRoomClosed", err)
		}
		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if _, err := r.Info(nil); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("Info(nil) after stop = %v, want ErrRoomClosed", err)
		}
		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if _, err := r.Standings(nil); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("Standings(nil) after stop = %v, want ErrRoomClosed", err)
		}
		//nolint:staticcheck // intentionally testing nil-ctx hardening after stop
		if _, err := r.QuestionSnapshot(nil, 0); !errors.Is(err, ErrRoomClosed) {
			t.Fatalf("QuestionSnapshot(nil) after stop = %v, want ErrRoomClosed", err)
		}
	})

	t.Run("mid_flight_ctx_cancel_on_send_and_wait", func(t *testing.T) {
		quiz := sheets.DemoQuiz()
		rWait := NewRoom("R46WT1", quiz)
		// Mark started without launching Run so requests enqueue and block waiting on respCh.
		rWait.started.Store(true)

		waitForRead := true
		waitCases := []struct {
			name string
			fn   func(context.Context) error
		}{
			{"join", func(c context.Context) error { _, _, err := rWait.JoinOrReclaimPlayer(c, "Ada", ""); return err }},
			{"session", func(c context.Context) error { _, _, err := rWait.PlayerSession(c, "p1"); return err }},
			{"config", func(c context.Context) error { return rWait.ConfigureRoom(c, &waitForRead, nil, "en") }},
			{"info", func(c context.Context) error { _, err := rWait.Info(c); return err }},
			{"standings", func(c context.Context) error { _, err := rWait.Standings(c); return err }},
			{"qsnap", func(c context.Context) error { _, err := rWait.QuestionSnapshot(c, 0); return err }},
		}

		var wg sync.WaitGroup
		for _, tc := range waitCases {
			tc := tc
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
				defer cancel()
				if err := tc.fn(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("wait %s: got %v, want context.DeadlineExceeded", tc.name, err)
				}
			}()
		}
		wg.Wait()

		rFull := NewRoom("R46FL1", quiz)
		rFull.started.Store(true)
		for i := 0; i < cap(rFull.joinCh); i++ {
			rFull.joinCh <- joinReq{respCh: make(chan joinResp, 1)}
		}
		for i := 0; i < cap(rFull.sessionCh); i++ {
			rFull.sessionCh <- playerSessionReq{respCh: make(chan playerSessionResp, 1)}
		}
		for i := 0; i < cap(rFull.configCh); i++ {
			rFull.configCh <- roomConfigReq{respCh: make(chan error, 1)}
		}
		for i := 0; i < cap(rFull.infoCh); i++ {
			rFull.infoCh <- infoReq{respCh: make(chan RoomInfo, 1)}
		}
		for i := 0; i < cap(rFull.standingsCh); i++ {
			rFull.standingsCh <- standingsReq{respCh: make(chan []PlayerState, 1)}
		}
		for i := 0; i < cap(rFull.qSnapCh); i++ {
			rFull.qSnapCh <- qSnapReq{respCh: make(chan qSnapResp, 1)}
		}

		fullCases := []struct {
			name string
			fn   func(context.Context) error
		}{
			{"join", func(c context.Context) error { _, _, err := rFull.JoinOrReclaimPlayer(c, "Grace", ""); return err }},
			{"session", func(c context.Context) error { _, _, err := rFull.PlayerSession(c, "p2"); return err }},
			{"config", func(c context.Context) error { return rFull.ConfigureRoom(c, &waitForRead, nil, "en") }},
			{"info", func(c context.Context) error { _, err := rFull.Info(c); return err }},
			{"standings", func(c context.Context) error { _, err := rFull.Standings(c); return err }},
			{"qsnap", func(c context.Context) error { _, err := rFull.QuestionSnapshot(c, 0); return err }},
		}

		for _, tc := range fullCases {
			tc := tc
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
				defer cancel()
				if err := tc.fn(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("full %s: got %v, want context.DeadlineExceeded", tc.name, err)
				}
			}()
		}
		wg.Wait()
	})
}

func TestGameEdgesR46UncoveredHelpersAndEdgePaths(t *testing.T) {
	t.Run("clone_player_state_nil_and_deep_copy", func(t *testing.T) {
		if got := clonePlayerState(nil); got.ID != "" || got.Answers != nil {
			t.Fatalf("clonePlayerState(nil) = %+v, want zero value", got)
		}
		orig := &PlayerState{
			ID:      "p1",
			Name:    "Alice",
			Answers: map[int]RoundAnswer{0: {Choice: 1, Correct: true, Points: 100}},
		}
		cp := clonePlayerState(orig)
		cp.Answers[0] = RoundAnswer{Choice: 2, Correct: false, Points: 0}
		if orig.Answers[0].Choice != 1 || !orig.Answers[0].Correct {
			t.Fatalf("mutating clone affected original: %+v", orig.Answers)
		}
	})

	t.Run("allocate_player_id_nil_gen_fallback", func(t *testing.T) {
		r := NewRoom("R46PID", sheets.DemoQuiz())
		r.playerIDGen = nil
		id, err := r.allocatePlayerID()
		if err != nil {
			t.Fatalf("allocatePlayerID: %v", err)
		}
		if raw, err := hex.DecodeString(id); err != nil || len(raw) != 16 {
			t.Fatalf("expected 16-byte hex ID, got %q (err=%v)", id, err)
		}
	})

	t.Run("bounds_and_all_connected_answered_paths", func(t *testing.T) {
		r := NewRoom("R46BND", sheets.DemoQuiz())
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		r.QIndex = -1
		if got := r.optionCounts(); got != nil {
			t.Fatalf("optionCounts out-of-bounds = %v, want nil", got)
		}
		r.startQuestion(timer, false)
		r.transitionToReveal()
		r.releaseIdleActiveQuestion()

		if r.Phase != PhaseLobby {
			t.Fatalf("phase changed on out-of-bounds calls: %s", r.Phase)
		}

		// When the only connected player already answered QIndex, startQuestion reveals immediately.
		r.QIndex = 0
		r.WaitForRead = false
		r.Players["p1"] = &PlayerState{
			ID:        "p1",
			Name:      "ReadyPlayer",
			Connected: true,
			Answers:   map[int]RoundAnswer{0: {Choice: 0, Correct: true, Points: 100}},
		}
		r.startQuestion(timer, false)
		if r.Phase != PhaseQuestionReveal {
			t.Fatalf("startQuestion with allConnectedAnswered: phase = %s, want %s", r.Phase, PhaseQuestionReveal)
		}
	})

	t.Run("unstarted_lifecycle_and_inbound_buffer_full", func(t *testing.T) {
		r := NewRoom("R46BUF", sheets.DemoQuiz())
		for i := 0; i < cap(r.lifecycleCh); i++ {
			r.lifecycleCh <- roomEvent{}
		}
		if r.enqueueLifecycle(roomEvent{}) {
			t.Fatal("expected enqueueLifecycle to return false when unstarted buffer is full")
		}

		for i := 0; i < cap(r.hostInboundCh); i++ {
			r.hostInboundCh <- InboundMsg{IsHost: true}
		}
		if r.SendInbound(InboundMsg{IsHost: true}) {
			t.Fatal("expected SendInbound(host) to return false when unstarted buffer is full")
		}

		for i := 0; i < cap(r.playerInboundCh); i++ {
			r.playerInboundCh <- InboundMsg{IsHost: false}
		}
		if r.SendInbound(InboundMsg{IsHost: false}) {
			t.Fatal("expected SendInbound(player) to return false when buffer is full")
		}
	})
}
