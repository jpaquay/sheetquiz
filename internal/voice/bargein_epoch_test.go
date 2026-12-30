package voice

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSendControlFrameForEpochFencing(t *testing.T) {
	ctrlCh := make(chan outFrame, 8)
	audioCh := make(chan outFrame, 8)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	b.mu.Lock()
	b.epoch = 3
	b.mu.Unlock()

	if b.sendStatusForEpoch("idle", "", 2) {
		t.Fatal("stale epoch control frame must be dropped")
	}
	if len(ctrlCh) != 0 {
		t.Fatalf("expected empty ctrlCh after stale drop, got %d", len(ctrlCh))
	}
	if b.Metrics().StaleFramesDropped != 1 {
		t.Fatalf("expected StaleFramesDropped=1, got %+v", b.Metrics())
	}

	if !b.sendStatusForEpoch("idle", "", 3) {
		t.Fatal("matching epoch control frame should succeed")
	}
	if !b.sendErrorForEpoch("unscoped", 0) {
		t.Fatal("unscoped (epoch=0) control frame should succeed")
	}
	if len(ctrlCh) != 2 {
		t.Fatalf("expected 2 queued control frames, got %d", len(ctrlCh))
	}

	// nil ctrlCh must fail fast without blocking.
	bNil := newUpstreamBridge(Config{}, nil, nil, writerDone)
	defer bNil.Close()
	if bNil.sendStatusForEpoch("ready", "", 0) {
		t.Fatal("expected nil ctrlCh send to return false")
	}

	b.Close()
	if b.sendStatusForEpoch("ready", "", 3) {
		t.Fatal("closed bridge must reject control frame")
	}
}

func TestReadUpstreamLoopInterruptedAfterErrorNoInvalidTransition(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"error":{"code":500,"message":"upstream boom"}}`))
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"interrupted":true}}`))
		_ = c.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:              "test-key",
		Model:               DefaultModel,
		Voice:               DefaultVoice,
		Endpoint:            "ws" + strings.TrimPrefix(srv.URL, "http"),
		IdleUpstreamTimeout: 5 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := b.Speak(ctx, "en", DefaultVoice, "Hello", 0, 1); err != nil {
		t.Fatalf("Speak: %v", err)
	}
	b.wg.Wait()

	m := b.Metrics()
	if m.InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions on error->interrupted->idle, got %+v (transitions=%+v)", m, b.Transitions())
	}
	if m.State != StateIdle {
		t.Fatalf("expected StateIdle, got %s", m.State)
	}
}

func TestReadUpstreamLoopUnexpectedCloseAndReadLimitRecovery(t *testing.T) {
	var connCount atomic.Int32
	sawResumeHandle := make(chan string, 1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		c.SetReadLimit(DefaultUpstreamWSReadLimit)

		_, setupRaw, err := c.Read(r.Context())
		if err != nil {
			return
		}
		n := connCount.Add(1)
		if n == 2 {
			var setupMsg struct {
				Setup struct {
					SessionResumption struct {
						Handle string `json:"handle"`
					} `json:"sessionResumption"`
				} `json:"setup"`
			}
			_ = json.Unmarshal(setupRaw, &setupMsg)
			sawResumeHandle <- setupMsg.Setup.SessionResumption.Handle
		}
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"setupComplete":{}}`))
		if _, _, err := c.Read(r.Context()); err != nil {
			return
		}
		if n == 1 {
			// Provide a resume handle, then abruptly drop the socket with an internal error.
			_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"sessionResumptionUpdate":{"newHandle":"resume-after-drop"}}`))
			_ = c.Close(websocket.StatusInternalError, "sudden drop")
			return
		}
		// Second connection succeeds cleanly and completes turn.
		_ = c.Write(r.Context(), websocket.MessageText, []byte(`{"serverContent":{"turnComplete":true}}`))
		_ = c.Close(websocket.StatusNormalClosure, "ok")
	}))
	defer srv.Close()

	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		APIKey:              "test-key",
		Model:               DefaultModel,
		Voice:               DefaultVoice,
		Endpoint:            "ws" + strings.TrimPrefix(srv.URL, "http"),
		IdleUpstreamTimeout: 5 * time.Second,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Turn 1 hits unexpected upstream close mid-turn.
	if err := b.Speak(ctx, "en", DefaultVoice, "First question", 0, 1); err != nil {
		t.Fatalf("Speak 1: %v", err)
	}
	b.wg.Wait()

	if b.State() != StateIdle {
		t.Fatalf("expected StateIdle after unexpected close, got %s", b.State())
	}

	// Turn 2 recovers seamlessly using the saved resume handle.
	if err := b.Speak(ctx, "en", DefaultVoice, "Second question", 1, 2); err != nil {
		t.Fatalf("Speak 2 recovery failed: %v", err)
	}
	b.wg.Wait()

	select {
	case h := <-sawResumeHandle:
		if h != "resume-after-drop" {
			t.Fatalf("expected resume handle %q on reconnect, got %q", "resume-after-drop", h)
		}
	default:
		t.Fatal("expected second upstream connection to receive resume handle")
	}
	if b.Metrics().InvalidTransitions != 0 {
		t.Fatalf("expected 0 invalid transitions during unexpected close recovery, got %+v", b.Metrics())
	}
}

func TestConcurrentBargeInControlEpochFencingRace(t *testing.T) {
	ctrlCh := make(chan outFrame, 256)
	audioCh := make(chan outFrame, 64)
	writerDone := make(chan struct{})
	stopDrain := make(chan struct{})
	var drainWG sync.WaitGroup
	drainWG.Add(1)
	go func() {
		defer drainWG.Done()
		for {
			select {
			case <-ctrlCh:
			case <-stopDrain:
				return
			}
		}
	}()

	b := newUpstreamBridge(Config{}, ctrlCh, audioCh, writerDone)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 50 {
				b.mu.Lock()
				ep := b.epoch
				b.mu.Unlock()
				if ep > 0 {
					b.sendStatusForEpoch("idle", "", ep-1)
				}
				b.sendControlJSONForEpoch(map[string]int{"g": id, "i": i}, ep)
			}
		}(g)
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 40 {
				b.Stop()
			}
		}()
	}

	wg.Wait()
	b.Close()
	close(writerDone)
	close(stopDrain)
	drainWG.Wait()

	if m := b.Metrics(); !m.Closed || m.State != StateClosed {
		t.Fatalf("expected terminal Closed state, got %+v", m)
	}
}
