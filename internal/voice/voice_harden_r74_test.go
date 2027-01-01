package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r74TestQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title: "R74 Voice Quiz",
		Questions: []sheets.QuestionSpec{
			{Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 10},
		},
	}
}

func TestVoiceHardenR74ServiceCloseRaceWithHandleWS(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r74TestQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("dummy-token-r74-signing-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	svc := NewService(Config{
		APIKey:             "dummy-token-r74",
		MaxConnsPerRoom:    16,
		MaxGlobalConns:     32,
		ClientPingInterval: 5 * time.Second,
		ClientPingTimeout:  2 * time.Second,
	})

	srv := httptest.NewServer(svc.HandleWS(hub, signer))
	defer srv.Close()

	wsURL := wsURLFromHTTP(srv.URL) + "/ws/voice?room=" + room.Code + "&token=" + hostTok

	// Verify beginSession/Close and acquireSlot/Close never race under concurrent dials.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, wsURL, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			for {
				if _, _, err := conn.Read(ctx); err != nil {
					return
				}
			}
		}()
	}

	time.Sleep(15 * time.Millisecond)

	var closeWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		closeWG.Add(1)
		go func() {
			defer closeWG.Done()
			svc.Close()
		}()
	}
	closeWG.Wait()
	wg.Wait()

	if err := svc.acquireSlot(room.Code); !errors.Is(err, errVoiceServiceClosed) {
		t.Fatalf("acquireSlot after Close = %v, want %v", err, errVoiceServiceClosed)
	}
	if svc.beginSession() {
		t.Fatal("beginSession after Close must return false")
	}

	svc.roomMu.Lock()
	total := svc.totalConns
	roomCount := len(svc.roomConns)
	svc.roomMu.Unlock()
	if total != 0 || roomCount != 0 {
		t.Fatalf("leaked slots after Close: total=%d rooms=%d", total, roomCount)
	}
}

func TestVoiceHardenR74HandleWSTearsDownOnRoomDone(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r74TestQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	signer, err := auth.NewSigner("dummy-token-r74-room-done")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	svc := NewService(Config{
		APIKey:             "dummy-token-r74",
		MaxConnsPerRoom:    1,
		MaxGlobalConns:     1,
		ClientPingInterval: 10 * time.Second,
		ClientPingTimeout:  2 * time.Second,
	})
	defer svc.Close()

	srv := httptest.NewServer(svc.HandleWS(hub, signer))
	defer srv.Close()

	wsURL := wsURLFromHTTP(srv.URL) + "/ws/voice?room=" + room.Code + "&token=" + hostTok
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Dial voice WS: %v", err)
	}
	defer conn.CloseNow()

	// Wait for initial STATUS ready frame.
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("Read ready frame: %v", err)
	}

	// Stop the room while the voice WS is still open; handler must exit promptly and free slot.
	room.Stop()

	readDone := make(chan error, 1)
	go func() {
		_, _, rerr := conn.Read(ctx)
		readDone <- rerr
	}()
	select {
	case err := <-readDone:
		if err == nil {
			t.Fatal("expected voice WS close error after room.Stop()")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for voice WS disconnect after room.Stop()")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.roomMu.Lock()
		total := svc.totalConns
		svc.roomMu.Unlock()
		if total == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	svc.roomMu.Lock()
	total := svc.totalConns
	svc.roomMu.Unlock()
	if total != 0 {
		t.Fatalf("voice slot leaked after room.Stop(): totalConns=%d", total)
	}

	// Upgrading against a room whose Done() is already closed must fail with 410 Gone.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ws/voice?room="+room.Code+"&token="+hostTok, nil)
	svc.HandleWS(hub, signer).ServeHTTP(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("HandleWS on stopped room status = %d, want %d", rec.Code, http.StatusGone)
	}
}

func TestVoiceHardenR74SendControlFrameCtxCancelUnblocks(t *testing.T) {
	ctrlCh := make(chan outFrame, 1)
	ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FULL"}`)}
	audioCh := make(chan outFrame, 1)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{APIKey: "dummy-token-r74"}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Pre-canceled context returns immediately even when ctrlCh is full.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if b.sendControlFrameForEpochCtx(canceledCtx, outFrame{msgType: websocket.MessageText, data: []byte(`{}`)}, 1) {
		t.Fatal("expected false for pre-canceled ctx")
	}

	// In-flight cancel unblocks a blocked sender without waiting for writerDone.
	ctx, cancelInFlight := context.WithCancel(context.Background())
	b.mu.Lock()
	ep := b.epoch
	if ep == 0 {
		b.bumpEpochLocked()
		ep = b.epoch
	}
	b.mu.Unlock()

	done := make(chan bool, 1)
	go func() {
		done <- b.sendControlFrameForEpochCtx(ctx, outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"STATUS"}`)}, ep)
	}()

	time.Sleep(15 * time.Millisecond)
	cancelInFlight()

	select {
	case ok := <-done:
		if ok {
			t.Fatal("expected sendControlFrameForEpochCtx to return false on ctx cancel")
		}
	case <-time.After(time.Second):
		t.Fatal("sendControlFrameForEpochCtx did not unblock on ctx cancellation")
	}
}

func TestVoiceHardenR74ResumeHandleClearedOnWriteFailAndNonRetryable(t *testing.T) {
	t.Run("non_retryable_first_attempt", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, _, _ = c.Read(r.Context())
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":400,"message":"invalid handle"}}`))
		}))
		defer srv.Close()

		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-token-r74",
			Model:                DefaultModel,
			Endpoint:             wsURLFromHTTP(srv.URL),
			MaxReconnectAttempts: 2,
			Sleep:                func(context.Context, time.Duration) error { return nil },
		}, make(chan outFrame, 8), make(chan outFrame, 8), writerDone)
		defer b.Close()

		b.mu.Lock()
		b.activeLang = "en"
		b.activeVoice = DefaultVoice
		b.resumeHandle = "poisoned-handle-r74"
		b.mu.Unlock()

		if err := b.Speak(context.Background(), "en", DefaultVoice, "hello", 0, 1); err == nil {
			t.Fatal("expected Speak error on non-retryable setup error")
		}
		b.mu.Lock()
		rh := b.resumeHandle
		b.mu.Unlock()
		if rh != "" {
			t.Fatalf("expected poisoned resumeHandle cleared on non-retryable first error, got %q", rh)
		}
	})

	t.Run("non_retryable_retry_attempt", func(t *testing.T) {
		var attempt atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			if attempt.Add(1) == 1 {
				_ = c.Close(websocket.StatusInternalError, "transient")
				return
			}
			_, _, _ = c.Read(r.Context())
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":400,"message":"expired handle"}}`))
		}))
		defer srv.Close()

		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-token-r74",
			Model:                DefaultModel,
			Endpoint:             wsURLFromHTTP(srv.URL),
			MaxReconnectAttempts: 2,
			Sleep:                func(context.Context, time.Duration) error { return nil },
		}, make(chan outFrame, 8), make(chan outFrame, 8), writerDone)
		defer b.Close()

		b.mu.Lock()
		b.activeLang = "en"
		b.activeVoice = DefaultVoice
		b.resumeHandle = "poisoned-retry-r74"
		b.mu.Unlock()

		if err := b.Speak(context.Background(), "en", DefaultVoice, "hello", 0, 1); err == nil {
			t.Fatal("expected Speak error on non-retryable retry error")
		}
		b.mu.Lock()
		rh := b.resumeHandle
		b.mu.Unlock()
		if rh != "" {
			t.Fatalf("expected poisoned resumeHandle cleared on non-retryable retry error, got %q", rh)
		}
	})

	t.Run("new_conn_write_failure", func(t *testing.T) {
		var seenHandles []string
		var mu sync.Mutex
		var dials atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			_, raw, err := c.Read(r.Context())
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
			if err := c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`)); err != nil {
				return
			}
			if dials.Add(1) == 1 {
				// Close immediately after setupComplete so newConn.Write fails or races close.
				_ = c.CloseNow()
				return
			}
			_, _, _ = c.Read(r.Context())
		}))
		defer srv.Close()

		writerDone := make(chan struct{})
		defer close(writerDone)
		b := newUpstreamBridge(Config{
			APIKey:               "dummy-token-r74",
			Model:                DefaultModel,
			Endpoint:             wsURLFromHTTP(srv.URL),
			MaxReconnectAttempts: 0,
			Sleep:                func(context.Context, time.Duration) error { return nil },
		}, make(chan outFrame, 8), make(chan outFrame, 8), writerDone)
		defer b.Close()

		b.mu.Lock()
		b.activeLang = "en"
		b.activeVoice = DefaultVoice
		b.resumeHandle = "stale-after-setup-r74"
		b.mu.Unlock()

		// Even if Write races and succeeds right before TCP close, force a second check
		// when Write reports error; otherwise confirm handle was passed on dial 1.
		err := b.Speak(context.Background(), "en", DefaultVoice, "turn1", 0, 1)
		if err != nil {
			b.mu.Lock()
			rh := b.resumeHandle
			b.mu.Unlock()
			if rh != "" {
				t.Fatalf("expected resumeHandle cleared after newConn.Write error (%v), got %q", err, rh)
			}
		} else {
			// Verify normal path still saw initial handle on first dial.
			mu.Lock()
			if len(seenHandles) == 0 || !strings.HasPrefix(seenHandles[0], "stale-after-setup-r74") {
				mu.Unlock()
				t.Fatalf("expected first dial to carry handle, got %#v", seenHandles)
			}
			mu.Unlock()
		}
	})
}

func TestVoiceHardenR74AllowTurnClockSkewAndOriginParity(t *testing.T) {
	var clkMu sync.Mutex
	now := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	svc := NewService(Config{
		APIKey:       "dummy-token-r74",
		TurnBurst:    1,
		TurnInterval: 10 * time.Second,
		Clock: func() time.Time {
			clkMu.Lock()
			defer clkMu.Unlock()
			return now
		},
	})
	defer svc.Close()

	if !svc.allowTurn("R74CLK") {
		t.Fatal("first allowTurn should succeed")
	}
	if svc.allowTurn("R74CLK") {
		t.Fatal("second allowTurn should be denied")
	}

	// Step clock backwards; lastSeen must stay monotonic and must not refill early.
	clkMu.Lock()
	origLastSeen := svc.roomTurns["R74CLK"].lastSeen
	now = now.Add(-20 * time.Second)
	clkMu.Unlock()
	if svc.allowTurn("R74CLK") {
		t.Fatal("backward clock step must not allow turn")
	}
	svc.roomMu.Lock()
	gotLastSeen := svc.roomTurns["R74CLK"].lastSeen
	svc.roomMu.Unlock()
	if !gotLastSeen.Equal(origLastSeen) {
		t.Fatalf("lastSeen regressed: got %v, want %v", gotLastSeen, origLastSeen)
	}

	clkMu.Lock()
	now = origLastSeen.Add(5 * time.Second)
	clkMu.Unlock()
	if svc.allowTurn("R74CLK") {
		t.Fatal("5s after origLastSeen must still be denied for 10s interval")
	}

	clkMu.Lock()
	now = origLastSeen.Add(10 * time.Second)
	clkMu.Unlock()
	if !svc.allowTurn("R74CLK") {
		t.Fatal("10s after origLastSeen should allow turn")
	}

	// Origin validation parity: reject wildcard-only pattern and malformed URL components.
	badOrigins := []string{
		"https://user:pass@quiz.example.test",
		"https://quiz.example.test/path",
		"https://quiz.example.test?q=1",
		"https://quiz.example.test#frag",
	}
	for _, origin := range badOrigins {
		req := httptest.NewRequest(http.MethodGet, "/ws/voice", nil)
		req.Host = "quiz.example.test"
		req.Header.Set("Origin", origin)
		if isAllowedWSOrigin(req, []string{"quiz.example.test"}) {
			t.Errorf("expected malformed Origin %q to be rejected", origin)
		}
	}

	reqWild := httptest.NewRequest(http.MethodGet, "/ws/voice", nil)
	reqWild.Host = "quiz.example.test"
	reqWild.Header.Set("Origin", "https://other.example.test")
	if isAllowedWSOrigin(reqWild, []string{"*"}) {
		t.Fatal("wildcard-only '*' origin pattern must be rejected")
	}
}
