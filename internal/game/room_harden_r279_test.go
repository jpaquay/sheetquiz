package game

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type roundTripFuncR279 func(*http.Request) (*http.Response, error)

func (f roundTripFuncR279) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newTestQuizR279(questionCount int) *sheets.QuizSpec {
	qs := make([]sheets.QuestionSpec, questionCount)
	for i := range qs {
		qs[i] = sheets.QuestionSpec{
			Index:        i,
			Prompt:       fmt.Sprintf("Prompt R279-%d", i+1),
			Type:         sheets.QuestionTypeMCQ,
			Options:      []string{"OptA", "OptB", "OptC", "OptD"},
			CorrectIndex: i % 4,
			TimeSec:      15,
		}
	}
	return &sheets.QuizSpec{
		Title:     "Hardening Quiz R279",
		Questions: qs,
	}
}

func makeFakeClientR279(id string, isHost bool, bufSize int) *ClientConn {
	return &ClientConn{
		ID:     id,
		IsHost: isHost,
		Conn:   new(websocket.Conn),
		SendCh: make(chan []byte, bufSize),
	}
}

func drainFramesR279(ch <-chan []byte) []map[string]any {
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

func TestRoomHardenR279StartNilExtendExpiredDeadlineAndWebhookGuards(t *testing.T) {
	t.Parallel()

	t.Run("Start nil context and idempotent Start Stop", func(t *testing.T) {
		r := NewRoom("R279ST", newTestQuizR279(1))
		// Stopping before Start is a safe no-op.
		r.Stop()

		r.Start(nil)
		// Second Start is a no-op and must not spawn a second actor.
		r.Start(context.Background())

		r.Stop()
		r.Stop()
		select {
		case <-r.Done():
		default:
			t.Fatal("expected Done() closed after Stop()")
		}
	})

	t.Run("HOST_EXTEND_TIMER handles past deadline negative reading and paused overflow", func(t *testing.T) {
		r := NewRoom("R279EX", newTestQuizR279(2))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		host := makeFakeClientR279("host-r279", true, 16)
		r.handleRegister(host)
		r.startQuestion(timer, false)

		// Push QDeadline into the past so base.Before(now) path triggers.
		r.QDeadline = time.Now().UTC().Add(-2 * time.Second)
		r.handleInbound(InboundMsg{
			IsHost:  true,
			Type:    "HOST_EXTEND_TIMER",
			Seconds: 5,
		}, timer)
		rem := time.Until(r.QDeadline)
		if rem <= 3*time.Second || rem > 6*time.Second {
			t.Fatalf("unexpected extended deadline remaining: %v", rem)
		}

		// Negative readingDuration resets safely to maxQuestionRemaining on extend.
		r.Reading = true
		r.readingDuration = -time.Second
		r.handleInbound(InboundMsg{
			IsHost:  true,
			Type:    "HOST_EXTEND_TIMER",
			Seconds: 10,
		}, timer)
		if r.readingDuration != maxQuestionRemaining {
			t.Fatalf("readingDuration = %v, want %v", r.readingDuration, maxQuestionRemaining)
		}

		// Near-max pausedRemaining clamps cleanly without overflow.
		r.Reading = false
		r.Paused = true
		r.pausedRemaining = maxQuestionRemaining - time.Second
		r.handleInbound(InboundMsg{
			IsHost:  true,
			Type:    "HOST_EXTEND_TIMER",
			Seconds: 30,
		}, timer)
		if r.pausedRemaining != maxQuestionRemaining {
			t.Fatalf("pausedRemaining = %v, want %v", r.pausedRemaining, maxQuestionRemaining)
		}

		// Out-of-range seconds (<=0 or >300) are ignored.
		prev := r.pausedRemaining
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 0}, timer)
		r.handleInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 301}, timer)
		if r.pausedRemaining != prev {
			t.Fatalf("invalid extend mutated pausedRemaining: %v -> %v", prev, r.pausedRemaining)
		}

		frames := drainFramesR279(host.SendCh)
		var sawSync bool
		for _, f := range frames {
			if f["type"] == "STATE_SYNC" {
				sawSync = true
				break
			}
		}
		if !sawSync {
			t.Fatal("expected STATE_SYNC frame after HOST_EXTEND_TIMER")
		}
	})

	t.Run("postWebhookSummary guards empty URL nil client nil response and oversized body", func(t *testing.T) {
		r := NewRoom("R279WH", newTestQuizR279(1))
		standings := []PlayerState{
			{ID: "p-secret-id", PublicID: "pub-1", Name: "UnitAlpha", Score: 100},
		}

		// Whitespace-only URL returns immediately without network activity.
		r.postWebhookSummary("   \t\n  ", r.Code, "Title", standings)

		// Nil client and empty URL return cleanly without panic.
		r.postWebhookSummaryWithClient(nil, "https://example.invalid/hook", r.Code, "Title", standings)
		r.postWebhookSummaryWithClient(&http.Client{}, "   ", r.Code, "Title", standings)

		// Custom RoundTripper returning (nil, nil) must not dereference nil response.
		nilRespClient := &http.Client{
			Transport: roundTripFuncR279(func(*http.Request) (*http.Response, error) {
				return nil, nil
			}),
		}
		r.postWebhookSummaryWithClient(nilRespClient, "https://example.invalid/hook", r.Code, "Title", standings)

		// Transport error must not panic.
		errClient := &http.Client{
			Transport: roundTripFuncR279(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("synthetic transport failure")
			}),
		}
		r.postWebhookSummaryWithClient(errClient, "https://example.invalid/hook", r.Code, "Title", standings)

		// Non-2xx with oversized body (>64KiB) drains boundedly and closes body,
		// and payload must omit internal player IDs.
		var capturedBody []byte
		var closed atomic.Bool
		bigBody := &trackingReadCloserR279{
			r:      bytes.NewReader(bytes.Repeat([]byte("x"), 128<<10)),
			closed: &closed,
		}
		non2xxClient := &http.Client{
			Transport: roundTripFuncR279(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Content-Type") != "application/json" {
					t.Errorf("unexpected Content-Type: %q", req.Header.Get("Content-Type"))
				}
				capturedBody, _ = io.ReadAll(req.Body)
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Body:       bigBody,
					Header:     make(http.Header),
				}, nil
			}),
		}
		r.postWebhookSummaryWithClient(non2xxClient, "https://example.invalid/hook", r.Code, "Title", standings)
		if !closed.Load() {
			t.Fatal("expected webhook response body to be closed")
		}
		if bytes.Contains(capturedBody, []byte("p-secret-id")) {
			t.Fatalf("webhook payload leaked internal player ID: %s", capturedBody)
		}
		if !bytes.Contains(capturedBody, []byte("UnitAlpha")) {
			t.Fatalf("webhook payload missing player name: %s", capturedBody)
		}
	})
}

type trackingReadCloserR279 struct {
	r      io.Reader
	closed *atomic.Bool
}

func (t *trackingReadCloserR279) Read(p []byte) (int, error) {
	return t.r.Read(p)
}

func (t *trackingReadCloserR279) Close() error {
	t.closed.Store(true)
	return nil
}

func TestRoomHardenR279SendInboundQueuesDeduplicateAndSnapshotIsolation(t *testing.T) {
	t.Parallel()

	t.Run("SendInbound non-blocking when pre-start host and player queues are full or stopped", func(t *testing.T) {
		r := NewRoom("R279QU", newTestQuizR279(1))

		// Fill hostInboundCh before Start().
		hostCap := cap(r.hostInboundCh)
		for i := range hostCap {
			if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}) {
				t.Fatalf("pre-start host SendInbound[%d] unexpectedly returned false", i)
			}
		}
		if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}) {
			t.Fatal("expected pre-start host SendInbound to return false when full")
		}

		// Fill playerInboundCh.
		playerCap := cap(r.playerInboundCh)
		for i := range playerCap {
			if !r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
				t.Fatalf("player SendInbound[%d] unexpectedly returned false", i)
			}
		}
		if r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
			t.Fatal("expected player SendInbound to return false when full")
		}

		r.Start(context.Background())
		r.Stop()

		if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_RESUME"}) {
			t.Fatal("expected host SendInbound after Stop to return false")
		}
		if r.SendInbound(InboundMsg{IsHost: false, Type: "PLAYER_ANSWER"}) {
			t.Fatal("expected player SendInbound after Stop to return false")
		}
	})

	t.Run("deduplicateName preserves rune cap across multi-byte collisions", func(t *testing.T) {
		r := NewRoom("R279DN", newTestQuizR279(1))
		base := strings.Repeat("é", maxNicknameRunes)
		seen := make(map[string]struct{})

		for i := range 15 {
			got := r.deduplicateName(base)
			if !utf8.ValidString(got) {
				t.Fatalf("iter %d produced invalid UTF-8: %q", i, got)
			}
			if n := utf8.RuneCountInString(got); n > maxNicknameRunes {
				t.Fatalf("iter %d exceeded maxNicknameRunes (%d > %d): %q", i, n, maxNicknameRunes, got)
			}
			key := strings.ToLower(got)
			if _, dup := seen[key]; dup {
				t.Fatalf("iter %d produced duplicate name %q", i, got)
			}
			seen[key] = struct{}{}
			r.Players[fmt.Sprintf("p%d", i)] = &PlayerState{
				ID:       fmt.Sprintf("p%d", i),
				PublicID: fmt.Sprintf("pub%d", i),
				Name:     got,
			}
		}
	})

	t.Run("buildStateSyncSnapshot caches host payload and isolates player view", func(t *testing.T) {
		r := NewRoom("R279SS", newTestQuizR279(2))
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()

		p, _, err := r.handleJoinWithCookie("UnitOne", "")
		if err != nil {
			t.Fatalf("join: %v", err)
		}
		host := makeFakeClientR279("host-r279", true, 16)
		player := makeFakeClientR279(p.ID, false, 16)
		r.handleRegister(host)
		r.handleRegister(player)

		r.startQuestion(timer, false)
		r.transitionToReveal()
		_ = drainFramesR279(host.SendCh)
		_ = drainFramesR279(player.SendCh)

		snap := r.buildStateSyncSnapshot()
		if r.sendStateSyncWithSnapshot(host, &snap) {
			t.Fatal("expected sendStateSyncWithSnapshot for host not to evict")
		}
		if len(snap.hostSyncBytes) == 0 {
			t.Fatal("expected hostSyncBytes to be populated after host sync")
		}
		if r.sendStateSyncWithSnapshot(player, &snap) {
			t.Fatal("expected sendStateSyncWithSnapshot for player not to evict")
		}

		// Second host client should receive identical cached hostSyncBytes.
		host2 := makeFakeClientR279("host-r279-2", true, 16)
		if r.sendStateSyncWithSnapshot(host2, &snap) {
			t.Fatal("expected sendStateSyncWithSnapshot for host2 not to evict")
		}
		rawH1 := <-host.SendCh
		rawH2 := <-host2.SendCh
		if !bytes.Equal(rawH1, rawH2) {
			t.Fatalf("expected cached hostSyncBytes to match across host connections:\nH1=%s\nH2=%s", rawH1, rawH2)
		}

		var playerMsg map[string]any
		rawP := <-player.SendCh
		if err := json.Unmarshal(rawP, &playerMsg); err != nil {
			t.Fatalf("unmarshal player sync: %v", err)
		}
		if playerMsg["type"] != "STATE_SYNC" {
			t.Fatalf("unexpected player sync type: %v", playerMsg["type"])
		}
		if isHost, ok := playerMsg["is_host"].(bool); !ok || isHost {
			t.Fatalf("expected player sync is_host=false, got %v (raw=%s)", playerMsg["is_host"], rawP)
		}
	})
}

func TestRoomHardenR279ConcurrentSendInboundExtendWebhookAndStopRace(t *testing.T) {
	t.Parallel()

	r := NewRoom("R279RC", newTestQuizR279(3))
	r.Start(context.Background())

	if _, err := r.JoinPlayer(context.Background(), "UnitConcurrent"); err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	hookClient := &http.Client{
		Transport: roundTripFuncR279(func(req *http.Request) (*http.Response, error) {
			_, _ = io.Copy(io.Discard, req.Body)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("ok")),
				Header:     make(http.Header),
			}, nil
		}),
	}

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				_ = r.SendInbound(InboundMsg{
					IsHost:  id%2 == 0,
					Type:    "HOST_EXTEND_TIMER",
					Seconds: (i % 5) + 1,
				})
				_ = r.LastActivity()
				_ = r.ConnectedCount()
				if i%10 == 0 {
					r.postWebhookSummaryWithClient(hookClient, "https://example.invalid/hook", r.Code, "RaceQuiz", []PlayerState{
						{ID: "secret-internal", PublicID: "pub-r", Name: "UnitRace", Score: i},
					})
				}
			}
		}(g)
	}

	// Stop concurrently while goroutines are sending inbound commands.
	doneStop := make(chan struct{})
	go func() {
		defer close(doneStop)
		time.Sleep(5 * time.Millisecond)
		r.Stop()
	}()

	wg.Wait()
	<-doneStop

	if r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"}) {
		t.Fatal("expected SendInbound false after Stop completed")
	}
}
