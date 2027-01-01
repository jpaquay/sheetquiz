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

func TestVoiceHardenR51NilGuards(t *testing.T) {
	signer, err := auth.NewSigner("r51-test-signing-key")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	svc := NewService(Config{APIKey: "r51-dummy-key"})
	defer svc.Close()

	if isAllowedWSOrigin(nil, []string{"quiz.example.test"}) {
		t.Fatal("expected nil request origin check to return false")
	}
	if _, _, ok := authenticateHost(nil, signer, room.Code); ok {
		t.Fatal("expected authenticateHost with nil request to fail")
	}
	if _, _, ok := authenticateHost(httptest.NewRequest(http.MethodGet, "/ws", nil), nil, room.Code); ok {
		t.Fatal("expected authenticateHost with nil signer to fail")
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(4)
		go func() {
			defer wg.Done()
			var nilSvc *Service
			rec := httptest.NewRecorder()
			nilSvc.HandleStatus(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("nil HandleStatus code = %d, want 503", rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			var nilSvc *Service
			rec := httptest.NewRecorder()
			nilSvc.HandleWS(hub, signer).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil))
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("nil HandleWS code = %d, want 503", rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			svc.HandleWS(nil, signer).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil))
			if rec.Code != http.StatusNotFound {
				t.Errorf("nil hub HandleWS code = %d, want 404", rec.Code)
			}
		}()
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			svc.HandleWS(hub, nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("nil signer HandleWS code = %d, want 401", rec.Code)
			}
		}()
	}
	wg.Wait()
}

func TestVoiceHardenR51HandleWSAcceptPingAndRevealError(t *testing.T) {
	signer, err := auth.NewSigner("r51-test-signing-key")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostToken := signer.SignHost(room.Code)

	svc := NewService(Config{
		APIKey:             "r51-dummy-key",
		ClientPingInterval: 20 * time.Millisecond,
		ClientPingTimeout:  100 * time.Millisecond,
	})
	defer svc.Close()

	// Non-WebSocket GET triggers websocket.Accept error path and releases the slot.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil)
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostToken})
	svc.HandleWS(hub, signer).ServeHTTP(rec, req)
	if rec.Code < 400 {
		t.Fatalf("expected upgrade rejection for plain GET, got %d", rec.Code)
	}

	srv := httptest.NewServer(svc.HandleWS(hub, signer))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + room.Code
	headers := http.Header{}
	headers.Add("Cookie", auth.HostCookieName+"="+hostToken)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: headers})
	if err != nil {
		t.Fatalf("dial HandleWS: %v", err)
	}
	defer conn.CloseNow()

	// Drain initial ready STATUS frame.
	if _, _, err := conn.Read(ctx); err != nil {
		t.Fatalf("read initial status: %v", err)
	}

	// Wait briefly so at least one client ping ticker fires.
	time.Sleep(55 * time.Millisecond)

	// Request SPEAK_REVEAL on an unrevealed question to exercise BuildRevealScript error path.
	revealCmd := `{"type":"SPEAK_REVEAL","question_index":0,"lang":"en"}`
	if err := conn.Write(ctx, websocket.MessageText, []byte(revealCmd)); err != nil {
		t.Fatalf("write SPEAK_REVEAL: %v", err)
	}

	msgType, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read reveal error frame: %v", err)
	}
	if msgType != websocket.MessageText {
		t.Fatalf("expected text frame, got %v", msgType)
	}
	var payload map[string]string
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal error frame: %v", err)
	}
	if payload["type"] != "ERROR" || !strings.Contains(payload["error"], "not been revealed") {
		t.Fatalf("unexpected reveal error payload: %+v", payload)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func TestVoiceHardenR51SendControlFrameDoneChUnblock(t *testing.T) {
	t.Run("unblocks_on_doneCh", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 1)
		writerDone := make(chan struct{})
		defer close(writerDone)

		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILL"}`)}

		done := make(chan bool, 1)
		go func() {
			done <- b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"BLOCKED"}`)}, 0)
		}()

		time.Sleep(15 * time.Millisecond)
		close(b.doneCh)

		select {
		case ok := <-done:
			if ok {
				t.Fatal("expected sendControlFrameForEpoch to return false on doneCh close")
			}
		case <-time.After(time.Second):
			t.Fatal("sendControlFrameForEpoch did not unblock when doneCh closed")
		}
		b.wg.Wait()
	})

	t.Run("unblocks_on_writerDone", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 1)
		audioCh := make(chan outFrame, 1)
		writerDone := make(chan struct{})

		b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
		defer b.Close()
		ctrlCh <- outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"FILL"}`)}

		done := make(chan bool, 1)
		go func() {
			done <- b.sendControlFrameForEpoch(outFrame{msgType: websocket.MessageText, data: []byte(`{"type":"BLOCKED"}`)}, 0)
		}()

		time.Sleep(15 * time.Millisecond)
		close(writerDone)

		select {
		case ok := <-done:
			if ok {
				t.Fatal("expected sendControlFrameForEpoch to return false on writerDone close")
			}
		case <-time.After(time.Second):
			t.Fatal("sendControlFrameForEpoch did not unblock when writerDone closed")
		}
	})
}

func TestVoiceHardenR51DialAndSetupWriteErrorAndNilCtx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		// Immediately abort connection so the client's setup Write fails.
		_ = c.CloseNow()
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 4)
	audioCh := make(chan outFrame, 4)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:   "r51-dummy-key",
		Endpoint: "ws" + strings.TrimPrefix(srv.URL, "http"),
		Model:    "gemini-2.5-flash-native-audio-preview-09-2025",
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	// Exercise canceled context on setup write (never panics on nil ctx either).
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.dialAndSetupForEpoch(canceledCtx, "en", DefaultVoice, "", 0); err == nil {
		t.Fatal("expected error when dialing with canceled context")
	}

	// Verify nil ctx does not panic when endpoint refuses connection.
	closedSrv := httptest.NewServer(http.NotFoundHandler())
	closedURL := "ws" + strings.TrimPrefix(closedSrv.URL, "http")
	closedSrv.Close()
	b.cfg.Endpoint = closedURL
	//nolint:staticcheck // intentionally verifying nil ctx guard
	if _, err := b.dialAndSetupForEpoch(nil, "en", DefaultVoice, "", 0); err == nil {
		t.Fatal("expected error dialing closed local server with nil ctx")
	}
}

func TestVoiceHardenR51DialAndSetupWithRetrySupersededInLoop(t *testing.T) {
	var dials atomic.Int32
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := dials.Add(1)
		if n >= 2 {
			http.Error(w, "temporary upstream failure", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "initial upstream failure", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	t.Run("superseded_after_retry_dial_failure", func(t *testing.T) {
		dials.Store(0)
		b := newUpstreamBridge(Config{
			APIKey:               "r51-dummy-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			Model:                "gemini-test",
			MaxReconnectAttempts: 3,
			ReconnectBaseBackoff: time.Millisecond,
			ReconnectMaxBackoff:  2 * time.Millisecond,
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		// Advance epoch as soon as the first retry sleep finishes and the retry dial fails.
		var hookCalled atomic.Bool
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if dials.Add(1) == 2 && hookCalled.CompareAndSwap(false, true) {
				b.mu.Lock()
				b.epoch = 42
				b.mu.Unlock()
			}
			http.Error(w, "upstream down", http.StatusServiceUnavailable)
		}))
		defer srv2.Close()
		b.cfg.Endpoint = "ws" + strings.TrimPrefix(srv2.URL, "http")
		b.sleepFn = func(context.Context, time.Duration) error { return nil }

		_, err := b.dialAndSetupWithRetry(context.Background(), "en", DefaultVoice, "", 0)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled when superseded after retry dial, got %v", err)
		}
		if got := dials.Load(); got != 2 {
			t.Fatalf("expected retry loop to stop at 2 dials after supersede, got %d", got)
		}
	})

	t.Run("canceled_before_retry_dial_after_sleep", func(t *testing.T) {
		dials.Store(0)
		b := newUpstreamBridge(Config{
			APIKey:               "r51-dummy-key",
			Endpoint:             "ws" + strings.TrimPrefix(srv.URL, "http"),
			Model:                "gemini-test",
			MaxReconnectAttempts: 3,
			ReconnectBaseBackoff: time.Millisecond,
			ReconnectMaxBackoff:  2 * time.Millisecond,
		}, ctrlCh, audioCh, writerDone)
		defer b.Close()

		ctx, cancel := context.WithCancel(context.Background())
		b.sleepFn = func(context.Context, time.Duration) error {
			cancel()
			return nil
		}

		_, err := b.dialAndSetupWithRetry(ctx, "en", DefaultVoice, "", 0)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled when ctx canceled during sleep, got %v", err)
		}
		if got := dials.Load(); got != 1 {
			t.Fatalf("expected 1 dial before canceled retry loop exit, got %d", got)
		}
	})
}
