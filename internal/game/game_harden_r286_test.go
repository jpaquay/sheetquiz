package game

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r286Quiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R286 Room Quiz",
		ScoringMode: "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Prompt A?",
				Options:      []string{"Opt 1", "Opt 2"},
				CorrectIndex: 0,
				TimeSec:      30,
			},
			{
				Index:           1,
				Type:            sheets.QuestionTypeText,
				Prompt:          "Prompt B?",
				AcceptedAnswers: []string{"unit"},
				CorrectAnswer:   "unit",
				TimeSec:         30,
			},
		},
	}
}

func TestGameHardenR286CookieReclaimDistinctPunctuationNicknames(t *testing.T) {
	r := NewRoom("R286PK", r286Quiz())
	ctx := context.Background()

	// Join a player with a punctuation-only nickname ("!!!").
	p1, reclaimed, err := r.handleJoinWithCookie("!!!", "")
	if err != nil || reclaimed {
		t.Fatalf("initial join failed: reclaimed=%v err=%v", reclaimed, err)
	}

	// Empty nickname with valid cookie still silently reclaims.
	got, reclaimed, err := r.handleJoinWithCookie("   ", p1.ID)
	if err != nil || !reclaimed || got.ID != p1.ID {
		t.Fatalf("empty-name cookie reclaim failed: got=%q want=%q reclaimed=%v err=%v", got.ID, p1.ID, reclaimed, err)
	}

	// Exact same punctuation-only nickname with valid cookie reclaims.
	got, reclaimed, err = r.handleJoinWithCookie("!!!", p1.ID)
	if err != nil || !reclaimed || got.ID != p1.ID {
		t.Fatalf("exact punctuation cookie reclaim failed: got=%q want=%q reclaimed=%v err=%v", got.ID, p1.ID, reclaimed, err)
	}

	// Distinct punctuation-only nickname ("???") must NOT match "!!!" via empty normKey.
	r.Locked = true
	if _, _, err := r.handleJoinWithCookie("???", p1.ID); !errors.Is(err, ErrRoomLocked) {
		t.Fatalf("locked distinct punctuation cookie reclaim = %v, want ErrRoomLocked", err)
	}

	// When unlocked, distinct punctuation-only nickname creates a separate player instead of reclaiming.
	r.Locked = false
	p2, reclaimed, err := r.handleJoinWithCookie("???", p1.ID)
	if err != nil || reclaimed || p2.ID == p1.ID {
		t.Fatalf("unlocked distinct punctuation join = (id=%q reclaimed=%v err=%v), want new distinct player", p2.ID, reclaimed, err)
	}

	// Alphanumeric player holding cookie must not match punctuation-only name either.
	alpha, _, err := r.handleJoinWithCookie("Unit A", "")
	if err != nil {
		t.Fatalf("alpha join error: %v", err)
	}
	p3, reclaimed, err := r.handleJoinWithCookie("!!!", alpha.ID)
	if err != nil || reclaimed || p3.ID == alpha.ID {
		t.Fatalf("alpha cookie with punctuation name = (id=%q reclaimed=%v err=%v), want distinct player", p3.ID, reclaimed, err)
	}

	// Sanity check room still answers PlayerSession after direct state setup.
	r.Start(ctx)
	defer r.Stop()
	if sess, ok, err := r.PlayerSession(ctx, p1.ID); err != nil || !ok || sess.ID != p1.ID {
		t.Fatalf("PlayerSession(%q) = (id=%q ok=%v err=%v)", p1.ID, sess.ID, ok, err)
	}
}

func TestGameHardenR286SendInboundHostFullUnblocksOnStop(t *testing.T) {
	// Pre-start host queue saturation returns false immediately instead of blocking.
	unstarted := NewRoom("R286HU", r286Quiz())
	for i := 0; i < cap(unstarted.hostInboundCh); i++ {
		if !unstarted.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
			t.Fatalf("expected enqueue %d to succeed before hostInboundCh fills", i)
		}
	}
	if unstarted.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected SendInbound to return false when unstarted room hostInboundCh is full")
	}

	// Started room: verify Run(nil) handles nil context safely without panicking.
	r := NewRoom("R286HS", r286Quiz())
	r.Start(context.Background())
	rNil := NewRoom("R286NL", r286Quiz())
	rNil.started.Store(true)
	for i := 0; i < cap(rNil.hostInboundCh); i++ {
		rNil.hostInboundCh <- InboundMsg{IsHost: true, Type: "HOST_LOCK"}
	}
	sendRes := make(chan bool, 1)
	go func() {
		sendRes <- rNil.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
	}()
	time.Sleep(15 * time.Millisecond)
	go rNil.Run(nil)
	select {
	case ok := <-sendRes:
		if !ok {
			t.Fatal("expected blocked host SendInbound to succeed once Run(nil) drained hostInboundCh")
		}
	case <-time.After(time.Second):
		t.Fatal("SendInbound remained blocked after Run(nil) started")
	}
	r.Stop()
	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"}) {
		t.Fatal("expected host SendInbound after Stop to return false")
	}
	if r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
		t.Fatal("expected player SendInbound after Stop to return false")
	}

	// Specifically exercise <-r.doneCh inside started host SendInbound by closing doneCh directly on a synthetic room.
	rClosed := NewRoom("R286DC", r286Quiz())
	rClosed.started.Store(true)
	for i := 0; i < cap(rClosed.hostInboundCh); i++ {
		rClosed.hostInboundCh <- InboundMsg{IsHost: true, Type: "HOST_LOCK"}
	}
	doneRes := make(chan bool, 1)
	go func() {
		doneRes <- rClosed.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
	}()
	time.Sleep(15 * time.Millisecond)
	close(rClosed.doneCh)
	select {
	case ok := <-doneRes:
		if ok {
			t.Fatal("expected blocked host SendInbound to return false when doneCh closes")
		}
	case <-time.After(time.Second):
		t.Fatal("blocked host SendInbound did not unblock on doneCh close")
	}
}

func TestGameHardenR286MergeAutoRevealPauseZeroAndWebhookGuards(t *testing.T) {
	r := NewRoom("R286MP", r286Quiz())
	timer := time.NewTimer(time.Hour)
	defer stopTimer(timer)

	src, _, err := r.handleJoinWithCookie("SrcUnit", "")
	if err != nil {
		t.Fatalf("join src: %v", err)
	}
	dst, _, err := r.handleJoinWithCookie("DstUnit", "")
	if err != nil {
		t.Fatalf("join dst: %v", err)
	}

	// Connect only src; leave dst offline so merging src into dst triggers auto-reveal if dst answered,
	// or leaves dst disconnected without hanging.
	srcConn := &ClientConn{ID: src.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	dstConn := &ClientConn{ID: dst.ID, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	r.handleRegister(srcConn)
	r.handleRegister(dstConn)

	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer)
	if r.Phase != PhaseQuestionActive {
		t.Fatalf("phase = %s, want QUESTION_ACTIVE", r.Phase)
	}
	// dst answers; src does NOT answer yet. Merging src into dst disconnects src and reveals immediately.
	r.handleInbound(InboundMsg{PlayerID: dst.ID, Type: "PLAYER_ANSWER", QuestionIndex: 0, Choice: 0}, timer)
	if r.Phase != PhaseQuestionActive {
		t.Fatalf("expected active phase while src has not answered, got %s", r.Phase)
	}
	r.handleInbound(InboundMsg{
		IsHost:         true,
		Type:           "HOST_MERGE_PLAYER",
		SourcePlayerID: src.PublicID,
		TargetPlayerID: dst.PublicID,
	}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected auto-reveal after merging unconnected responder, got %s", r.Phase)
	}

	// Advance to question 1, pause with already-expired deadline (pausedRemaining == 0), then resume -> immediate reveal.
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // LEADERBOARD
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}, timer) // Q1 ACTIVE
	if r.Phase != PhaseQuestionActive || r.QIndex != 1 {
		t.Fatalf("expected Q1 ACTIVE, got phase=%s idx=%d", r.Phase, r.QIndex)
	}
	r.QDeadline = time.Now().UTC().Add(-time.Second)
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if !r.Paused || r.pausedRemaining != 0 {
		t.Fatalf("expected paused with 0 remaining, got paused=%v rem=%v", r.Paused, r.pausedRemaining)
	}
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}, timer)
	if r.Phase != PhaseQuestionReveal {
		t.Fatalf("expected immediate reveal on resume with zero remaining, got %s", r.Phase)
	}

	// Exercise webhook guard paths (whitespace URL, nil client, empty URL, non-2xx, valid 200).
	r.postWebhookSummary("   \t  ", r.Code, r.Quiz.Title, nil)
	r.postWebhookSummaryWithClient(nil, "http://127.0.0.1:1/hook", r.Code, r.Quiz.Title, nil)
	r.postWebhookSummaryWithClient(&http.Client{}, "   ", r.Code, r.Quiz.Title, nil)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
			return
		}
		var body struct {
			RoomCode  string            `json:"room_code"`
			Standings []WebhookStanding `json:"standings"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Errorf("decode webhook payload: %v", err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	standings := r.sortedLeaderboard()
	r.postWebhookSummaryWithClient(srv.Client(), srv.URL, r.Code, r.Quiz.Title, standings)
	r.postWebhookSummaryWithClient(srv.Client(), srv.URL, r.Code, r.Quiz.Title, standings)
	if got := hits.Load(); got != 2 {
		t.Fatalf("webhook hits = %d, want 2", got)
	}

	// Verify HOST_EXTEND_TIMER while paused saturates cleanly at maxQuestionRemaining.
	r.Phase = PhaseQuestionActive
	r.Paused = true
	r.pausedRemaining = maxQuestionRemaining - 5*time.Second
	r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 60}, timer)
	if r.pausedRemaining != maxQuestionRemaining {
		t.Fatalf("pausedRemaining = %v, want %v", r.pausedRemaining, maxQuestionRemaining)
	}
}

func TestGameHardenR286ConcurrentJoinCookieMergeInboundAndStopRace(t *testing.T) {
	hub := NewHubWithMaxRooms(time.Minute, 25*time.Millisecond, 8)
	defer hub.Close()

	r, err := hub.CreateRoom(r286Quiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var joinedMu sync.Mutex
	joinedIDs := make([]string, 0, 16)

	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 8; j++ {
				name := "!!!"
				if (worker+j)%2 == 0 {
					name = fmt.Sprintf("Unit-%d-%d", worker, j)
				}
				cookie := ""
				joinedMu.Lock()
				if len(joinedIDs) > 0 {
					cookie = joinedIDs[(worker+j)%len(joinedIDs)]
				}
				joinedMu.Unlock()
				p, _, err := r.JoinOrReclaimPlayer(ctx, name, cookie)
				if err == nil && p.ID != "" {
					joinedMu.Lock()
					if len(joinedIDs) < 32 {
						joinedIDs = append(joinedIDs, p.ID)
					}
					joinedMu.Unlock()
				}
			}
		}(i)
	}

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 12; j++ {
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_LOCK"})
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"})
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
				_, _ = r.Info(ctx)
				_, _ = r.Standings(ctx)
				_, _ = r.QuestionSnapshot(ctx, j%2)
				if j == 5 && worker == 0 {
					joinedMu.Lock()
					if len(joinedIDs) >= 2 {
						r.SendInbound(InboundMsg{
							IsHost:         true,
							Type:           "HOST_MERGE_PLAYER",
							SourcePlayerID: joinedIDs[0],
							TargetPlayerID: joinedIDs[1],
						})
					}
					joinedMu.Unlock()
				}
			}
		}(i)
	}

	wg.Wait()
	r.Stop()
	if _, err := r.Info(context.Background()); !errors.Is(err, ErrRoomClosed) {
		t.Fatalf("Info after Stop = %v, want ErrRoomClosed", err)
	}
}
