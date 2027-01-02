package game

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r271RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r271RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type r271TrackingReadCloser struct {
	io.Reader
	closed atomic.Bool
}

func (c *r271TrackingReadCloser) Close() error {
	c.closed.Store(true)
	return nil
}

func TestGameHardenR271LifecycleAndHostInboundUnblockOnStop(t *testing.T) {
	r := NewRoom("R271A", &sheets.QuizSpec{
		Title: "R271 Shutdown Quiz",
		Questions: []sheets.QuestionSpec{
			{Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	})
	dummyConn := &ClientConn{ID: "p1", IsHost: true, SendCh: make(chan []byte, 1)}

	// While not started, Register/SendInbound use non-blocking sends and return false once full.
	for i := 0; i < cap(r.lifecycleCh); i++ {
		if !r.Register(dummyConn) {
			t.Fatalf("expected pre-start Register %d to succeed", i)
		}
	}
	if r.Register(dummyConn) {
		t.Fatal("expected pre-start Register to return false when lifecycleCh is full")
	}
	hostMsg := InboundMsg{IsHost: true, Type: "HOST_LOCK"}
	for i := 0; i < cap(r.hostInboundCh); i++ {
		if !r.SendInbound(hostMsg) {
			t.Fatalf("expected pre-start host SendInbound %d to succeed", i)
		}
	}
	if r.SendInbound(hostMsg) {
		t.Fatal("expected pre-start host SendInbound to return false when hostInboundCh is full")
	}

	// Mark room started without running the actor loop yet so callers enter the blocking select
	// waiting on <-r.doneCh, then cancel and close doneCh via Run(canceledCtx).
	r.started.Store(true)

	results := make(chan bool, 3)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		results <- r.Register(dummyConn)
	}()
	go func() {
		defer wg.Done()
		results <- r.Unregister(dummyConn)
	}()
	go func() {
		defer wg.Done()
		results <- r.SendInbound(hostMsg)
	}()

	// Allow goroutines to block on the full channels, then close doneCh directly so Run
	// cannot pseudo-randomly drain one buffered item ahead of <-ctx.Done().
	time.Sleep(15 * time.Millisecond)
	close(r.doneCh)

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked lifecycle/host senders did not unblock after doneCh closed")
	}
	close(results)
	for ok := range results {
		if ok {
			t.Fatal("expected blocked enqueue after room shutdown to return false")
		}
	}
}

func TestGameHardenR271WebhookMalformedURLAndLargeNon2xxBody(t *testing.T) {
	r := NewRoom("R271W", &sheets.QuizSpec{Title: "R271 Webhook"})
	standings := []PlayerState{
		{ID: "secret-id-1", PublicID: "pub-1", Name: "Player One", Score: 1000},
	}

	var calls atomic.Int32
	client := &http.Client{Transport: r271RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("unexpected transport call")
	})}

	// Empty/whitespace URL, nil client, and control-char URL must return safely without invoking transport.
	r.postWebhookSummaryWithClient(client, " \t ", r.Code, r.Quiz.Title, standings)
	r.postWebhookSummaryWithClient(nil, "https://webhook.example.test/r271", r.Code, r.Quiz.Title, standings)
	r.postWebhookSummaryWithClient(client, "https://webhook.example.test/\x7fhook", r.Code, r.Quiz.Title, standings)
	if got := calls.Load(); got != 0 {
		t.Fatalf("expected 0 transport calls for invalid inputs, got %d", got)
	}

	// Nil response from transport must not panic.
	nilRespClient := &http.Client{Transport: r271RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, nil
	})}
	r.postWebhookSummaryWithClient(nilRespClient, "https://webhook.example.test/nil", r.Code, r.Quiz.Title, standings)

	// Non-2xx response with oversized (>64 KiB) body must be boundedly drained and closed.
	largeBody := &r271TrackingReadCloser{Reader: bytes.NewReader(bytes.Repeat([]byte("x"), 96<<10))}
	non2xxClient := &http.Client{Transport: r271RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", req.Method)
		}
		if ct := req.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected application/json, got %q", ct)
		}
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     make(http.Header),
			Body:       largeBody,
		}, nil
	})}
	r.postWebhookSummaryWithClient(non2xxClient, "https://webhook.example.test/502", r.Code, r.Quiz.Title, standings)
	if !largeBody.closed.Load() {
		t.Fatal("expected non-2xx response body to be closed")
	}

	// postWebhookSummary rejects loopback targets via SafeHTTPClient without following redirects.
	var redirected atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target.URL, http.StatusFound)
	}))
	defer redirector.Close()
	r.postWebhookSummary(redirector.URL, r.Code, r.Quiz.Title, standings)
	if redirected.Load() {
		t.Fatal("expected postWebhookSummary not to follow redirect to target server")
	}
}

func TestGameHardenR271ModelScoreAndNormalizationEdges(t *testing.T) {
	scoreCases := []struct {
		name     string
		mode     string
		elapsed  time.Duration
		duration time.Duration
		streak   int
		want     int
	}{
		{"classic_base", "classic", 10 * time.Second, 20 * time.Second, 1, 1000},
		{"classic_streak_0", "classic", 0, 20 * time.Second, 0, 1000},
		{"classic_streak_2", "classic", 0, 20 * time.Second, 2, 1100},
		{"classic_streak_5", "classic", 0, 20 * time.Second, 5, 1400},
		{"classic_streak_6_cap", "classic", 0, 20 * time.Second, 6, 1500},
		{"classic_streak_20_cap", "classic", 0, 20 * time.Second, 20, 1500},
		{"speed_negative_elapsed_clamped", "speed", -5 * time.Second, 20 * time.Second, 1, 1000},
		{"speed_zero_duration_flat", "speed", 5 * time.Second, 0, 1, 1000},
		{"speed_half_duration", "speed", 10 * time.Second, 20 * time.Second, 1, 750},
		{"speed_over_duration_floor", "speed", 40 * time.Second, 20 * time.Second, 1, 500},
		{"speed_floor_plus_streak_cap", "speed", 40 * time.Second, 20 * time.Second, 9, 1000},
	}
	for _, tc := range scoreCases {
		if got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.streak); got != tc.want {
			t.Errorf("%s: CalculateScore = %d, want %d", tc.name, got, tc.want)
		}
	}

	// Text wildcard rejects punctuation-only input whose normalized text is empty.
	wildQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}}
	if IsOpenAnswerCorrect(wildQ, "  !!! ...  ") {
		t.Error("expected punctuation-only answer to fail wildcard text question")
	}
	if !IsOpenAnswerCorrect(wildQ, "ok") {
		t.Error("expected non-empty text answer to pass wildcard question")
	}

	// Folding/ligature/combining-mark/format-rune normalization.
	textQ := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"oeuvre aegis strasse cafe"}}
	if !IsOpenAnswerCorrect(textQ, "œuvre\u200b ægis\ufeff straße café\u00ad") {
		t.Error("expected ligatures, NFD/accent folding, and Cf runes to match")
	}
	if !IsOpenAnswerCorrect(textQ, "OEUVRE AEGIS STRASSE cafe\u0301") {
		t.Error("expected NFD combining accent to match folded answer")
	}

	// Numeric edge tolerances: NaN, +Inf, negative clamp to 0; Unicode minus & EU decimal comma.
	for _, tol := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -2.5} {
		numQ := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"\u221212,5"}, Tolerance: tol}
		if !IsOpenAnswerCorrect(numQ, "-12.5") {
			t.Errorf("tol=%v: expected exact Unicode-minus/EU-comma match", tol)
		}
		if IsOpenAnswerCorrect(numQ, "-12.6") {
			t.Errorf("tol=%v: expected out-of-tolerance mismatch when tol clamped to 0", tol)
		}
	}
	// Empty/invalid accepted answer entries are skipped safely.
	numSkipQ := sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"not-a-num", "3,14"}, Tolerance: 0.01}
	if !IsOpenAnswerCorrect(numSkipQ, "3.145") {
		t.Error("expected valid fallback numeric answer to match after skipping invalid target")
	}
}

func TestGameHardenR271ConcurrentSnapshotWebhookAndExtendRace(t *testing.T) {
	quiz := &sheets.QuizSpec{
		Title:       "R271 Race Quiz",
		ScoringMode: "speed",
		Questions: []sheets.QuestionSpec{
			{Type: sheets.QuestionTypeMCQ, Prompt: "Q1", Options: []string{"A", "B", "C"}, CorrectIndex: 1, TimeSec: 20},
		},
	}
	r := NewRoom("R271R", quiz)
	// Seed players with colliding names across case/length boundaries to exercise deduplicateName.
	longBase := strings.Repeat("é", maxNicknameRunes)
	r.Players["id-1"] = &PlayerState{ID: "id-1", PublicID: "p1", Name: longBase}
	r.Players["id-2"] = &PlayerState{ID: "id-2", PublicID: "p2", Name: r.deduplicateName(longBase)}
	if got := r.Players["id-2"].Name; utf8.RuneCountInString(got) > maxNicknameRunes || got == longBase {
		t.Fatalf("unexpected deduplicated name %q (runes=%d)", got, utf8.RuneCountInString(got))
	}
	for n := 3; n <= 12; n++ {
		name := r.deduplicateName(strings.ToUpper(longBase))
		if utf8.RuneCountInString(name) > maxNicknameRunes {
			t.Fatalf("deduplicated name exceeded maxNicknameRunes: %q (%d)", name, utf8.RuneCountInString(name))
		}
		id := fmt.Sprintf("id-%d", n)
		r.Players[id] = &PlayerState{ID: id, PublicID: fmt.Sprintf("p%d", n), Name: name}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start(ctx)
	defer r.Stop()

	host := &ClientConn{ID: "host-1", IsHost: true, SendCh: make(chan []byte, 64)}
	if !r.Register(host) {
		t.Fatal("failed to register host")
	}
	if !r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_NEXT"}) {
		t.Fatal("failed to start question")
	}

	okClient := &http.Client{Transport: r271RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("{}")),
		}, nil
	})}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				secs := []int{-10, 0, 5, 300, 301}[(i+j)%5]
				r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: secs})
				if j%4 == 0 {
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_PAUSE"})
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_EXTEND_TIMER", Seconds: 15})
					r.SendInbound(InboundMsg{IsHost: true, Type: "HOST_RESUME"})
				}
				standings, _ := r.Standings(ctx)
				r.postWebhookSummaryWithClient(okClient, "https://webhook.example.test/r271-"+strconv.Itoa(i), r.Code, quiz.Title, standings)
				_, _ = r.Info(ctx)
			}
		}()
	}
	wg.Wait()
}
