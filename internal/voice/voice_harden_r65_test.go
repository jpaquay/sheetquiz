package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceHardenR65ServiceNilAndZeroValueSafety(t *testing.T) {
	var nilSvc *Service
	nilSvc.Close()
	if err := nilSvc.acquireSlot("R65ROOM"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("nilSvc.acquireSlot err = %v, want %v", err, errGlobalVoiceCapReached)
	}
	nilSvc.releaseSlot("R65ROOM")
	if nilSvc.allowTurn("R65ROOM") {
		t.Fatal("nilSvc.allowTurn must fail closed")
	}

	var zeroSvc Service
	zeroSvc.Close()
	if err := zeroSvc.acquireSlot("R65ROOM"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("zeroSvc.acquireSlot err = %v, want %v", err, errGlobalVoiceCapReached)
	}
	zeroSvc.releaseSlot("R65ROOM")
	if zeroSvc.allowTurn("R65ROOM") {
		t.Fatal("zeroSvc.allowTurn with zero TurnInterval/TurnBurst must fail closed")
	}

	// Verify allowTurn respects injected Clock instead of wall clock.
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	svc := NewService(Config{
		APIKey:       "dummy-token-r65",
		TurnBurst:    1,
		TurnInterval: 10 * time.Second,
		Clock: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})
	defer svc.Close()

	if !svc.allowTurn("R65CLK") {
		t.Fatal("first allowTurn should succeed")
	}
	if svc.allowTurn("R65CLK") {
		t.Fatal("second allowTurn without clock advance should be denied")
	}
	mu.Lock()
	now = now.Add(10 * time.Second)
	mu.Unlock()
	if !svc.allowTurn("R65CLK") {
		t.Fatal("allowTurn after injected clock advance should succeed")
	}
}

func TestVoiceHardenR65HandleWSRejectsAfterClose(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	quiz := &sheets.QuizSpec{
		Title: "R65 Voice",
		Questions: []sheets.QuestionSpec{
			{Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
	room, err := hub.CreateRoom(quiz)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	signer, err := auth.NewSigner("dummy-token-r65-signing-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	svc := NewService(Config{APIKey: "dummy-token-r65"})
	svc.Close()

	handler := svc.HandleWS(hub, signer)
	req := httptest.NewRequest(http.MethodGet, "/ws/voice?room="+room.Code+"&token="+hostTok, nil)
	rec := httptest.NewRecorder()
	handler(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("HandleWS after Close status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestVoiceHardenR65SpeakNilCtxAndStaleResumeCleared(t *testing.T) {
	var seenHandles []string
	var mu sync.Mutex
	var dialCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		n := dialCount.Add(1)

		_, raw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var payload struct {
			Setup struct {
				SessionResumption struct {
					Handle string `json:"handle"`
				} `json:"sessionResumption"`
			} `json:"setup"`
		}
		_ = json.Unmarshal(raw, &payload)
		mu.Lock()
		seenHandles = append(seenHandles, payload.Setup.SessionResumption.Handle)
		mu.Unlock()

		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
			return
		}
		// Force close on the first connection after Speak returns so a subsequent
		// reused-connection write fails mid-turn and falls through to a fresh dial.
		if n == 1 {
			_, _, _ = conn.Read(r.Context())
			_ = conn.Close(websocket.StatusGoingAway, "drop")
			return
		}
		_, _, _ = conn.Read(r.Context())
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:               "dummy-token-r65",
		Model:                DefaultModel,
		Endpoint:             wsURLFromHTTP(srv.URL),
		MaxReconnectAttempts: 1,
		ReconnectBaseBackoff: 5 * time.Millisecond,
		ReconnectMaxBackoff:  10 * time.Millisecond,
		Sleep:                func(context.Context, time.Duration) error { return nil },
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	var nilCtx context.Context
	if err := b.Speak(nilCtx, "en", DefaultVoice, "first turn", 0, 1); err != nil {
		t.Fatalf("Speak(nilCtx) error = %v", err)
	}

	// Deterministically stage a dead reused connection with a stale resumeHandle and
	// no attached readUpstreamLoop (bump epoch so conn 1's reader sees itself superseded).
	deadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = c.Close(websocket.StatusGoingAway, "dead-reused")
	}))
	defer deadSrv.Close()
	dialCtx, dialCancel := context.WithTimeout(context.Background(), 5*time.Second)
	deadConn, _, err := websocket.Dial(dialCtx, wsURLFromHTTP(deadSrv.URL), nil)
	dialCancel()
	if err != nil {
		t.Fatalf("dial deadConn: %v", err)
	}
	_ = deadConn.CloseNow()

	b.mu.Lock()
	prevConn := b.conn
	b.bumpEpochLocked()
	b.conn = deadConn
	b.activeLang = "en"
	b.activeVoice = DefaultVoice
	b.resumeHandle = "stale-handle-r65"
	b.turnActive = false
	b.turnsOnConn = maxTurnsPerUpstreamConn - 1
	b.mu.Unlock()
	if prevConn != nil {
		_ = prevConn.CloseNow()
	}

	if err := b.Speak(context.Background(), "en", DefaultVoice, "second turn", 1, 2); err != nil {
		t.Fatalf("Speak after stale conn close error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenHandles) < 2 {
		t.Fatalf("expected at least 2 dials, got handles=%#v", seenHandles)
	}
	if seenHandles[len(seenHandles)-1] != "" {
		t.Fatalf("expected stale resumeHandle to be cleared on redial, got %q", seenHandles[len(seenHandles)-1])
	}
}

func TestVoiceHardenR65StateMachineAndSendControlAfterClose(t *testing.T) {
	if isValidState(BridgeState("r65-invalid")) {
		t.Fatal("invalid state accepted")
	}
	if isValidTransition(StateClosed, StateIdle) {
		t.Fatal("StateClosed -> StateIdle must be rejected")
	}
	if isValidTransition(StateError, StateInterrupted) {
		t.Fatal("StateError -> StateInterrupted must be rejected")
	}
	var nilAPI *geminiAPIError
	if nilAPI.Error() != "" || isNonRetryableGeminiError(nilAPI) {
		t.Fatal("typed-nil *geminiAPIError must be safe and retryable=false")
	}
	if err := defaultSleep(nil, 0); err != nil {
		t.Fatalf("defaultSleep(nil, 0) = %v", err)
	}

	// Fill ctrlCh completely, close bridge, verify sendControlFrameForEpoch exits immediately without blocking/panicking.
	ctrlCh := make(chan outFrame, 1)
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FULL"}`)}
	audioCh := make(chan outFrame, 1)
	writerDone := make(chan struct{})
	b := newUpstreamBridge(Config{APIKey: "dummy-token-r65"}, ctrlCh, audioCh, writerDone)
	b.Close()
	close(writerDone)

	if b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"DROP"}`)}, 1) {
		t.Fatal("sendControlFrameForEpoch must return false after Close")
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_ = b.Metrics()
				_ = b.State()
				_ = b.Transitions()
				_ = b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{}`)}, 0)
			}
		}()
	}
	wg.Wait()
}
