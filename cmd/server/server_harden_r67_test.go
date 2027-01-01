package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestRateLimiterClockSkewAndConcurrentEvictionR67(t *testing.T) {
	var clkMu sync.Mutex
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	lim := newIPRateLimiterWithCap(2, time.Minute, 16)
	lim.nowFn = func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return now
	}

	// Exhaust burst for a single IP.
	ip := "198.51.100.10"
	if !lim.Allow(ip) || !lim.Allow(ip) {
		t.Fatal("expected burst=2 allowed")
	}
	if lim.Allow(ip) {
		t.Fatal("expected 3rd call rejected")
	}

	// Step clock backwards by 30s; lastSeen must stay monotonic and no tokens may refill.
	clkMu.Lock()
	origLastSeen := lim.buckets[ip].lastSeen
	now = now.Add(-30 * time.Second)
	clkMu.Unlock()
	if lim.Allow(ip) {
		t.Fatal("backward clock step must not refill tokens")
	}
	lim.mu.Lock()
	gotLastSeen := lim.buckets[ip].lastSeen
	lim.mu.Unlock()
	if !gotLastSeen.Equal(origLastSeen) {
		t.Fatalf("lastSeen regressed on backward clock step: got %v, want %v", gotLastSeen, origLastSeen)
	}

	// Advance clock back to original + 10s (still < 30s needed for 1 token at 2/min).
	clkMu.Lock()
	now = origLastSeen.Add(10 * time.Second)
	clkMu.Unlock()
	if lim.Allow(ip) {
		t.Fatal("10s after original timestamp must not refill 1 full token at 2/min")
	}

	// Advance to original + 30s -> exactly 1 token refilled.
	clkMu.Lock()
	now = origLastSeen.Add(30 * time.Second)
	clkMu.Unlock()
	if !lim.Allow(ip) {
		t.Fatal("30s after original timestamp should refill 1 token at 2/min")
	}
	if lim.Allow(ip) {
		t.Fatal("expected bucket exhausted again after single refilled token")
	}

	// Concurrent churn across many distinct keys keeps hard cap and LRU/map parity intact.
	concLim := newIPRateLimiterWithCap(4, time.Minute, 32)
	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 120; i++ {
				key := fmt.Sprintf("203.0.113.%d", (worker*17+i)%250)
				_ = concLim.Allow(key)
				if i%15 == 0 {
					_ = concLim.Allow(fmt.Sprintf("2001:db8:%x::", (worker+i)%16))
				}
			}
		}(g)
	}
	wg.Wait()

	concLim.mu.Lock()
	bucketCount := len(concLim.buckets)
	lruLen := concLim.lru.Len()
	concLim.mu.Unlock()
	if bucketCount > 32 {
		t.Fatalf("rate limiter exceeded maxBuckets: got %d, want <= 32", bucketCount)
	}
	if bucketCount != lruLen {
		t.Fatalf("rate limiter map/LRU desync: len(buckets)=%d lru.Len()=%d", bucketCount, lruLen)
	}
}

func TestClientIPAndTrustedOriginMultiHeaderR67(t *testing.T) {
	if got := clientIP(nil); got != "unknown" {
		t.Fatalf("clientIP(nil) = %q, want unknown", got)
	}
	if isTrustedOriginHost(nil, "https://quiz.example.test", []string{"quiz.example.test"}) {
		t.Fatal("isTrustedOriginHost(nil) must return false")
	}

	// Whitespace-only RemoteAddr must normalize to "unknown".
	wsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	wsReq.RemoteAddr = "   "
	if got := clientIP(wsReq); got != "unknown" {
		t.Fatalf("clientIP(whitespace) = %q, want unknown", got)
	}

	// Multi-line X-Forwarded-For: attacker spoofed the first header line, proxy appended the second.
	multiXFF := httptest.NewRequest(http.MethodGet, "/", nil)
	multiXFF.RemoteAddr = "100.64.1.10:8080"
	multiXFF.Header.Add("X-Forwarded-For", "192.0.2.55")
	multiXFF.Header.Add("X-Forwarded-For", "203.0.113.42, 10.0.0.9")
	if got := clientIP(multiXFF); got != "203.0.113.42" {
		t.Fatalf("clientIP(multi-line XFF) = %q, want 203.0.113.42", got)
	}

	// Multi-line X-Forwarded-For where the rightmost header is all-internal falls through to the previous line.
	multiInternal := httptest.NewRequest(http.MethodGet, "/", nil)
	multiInternal.RemoteAddr = "127.0.0.1:9000"
	multiInternal.Header.Add("X-Forwarded-For", "::ffff:198.51.100.77")
	multiInternal.Header.Add("X-Forwarded-For", "100.64.0.1, ::1, not-an-ip")
	if got := clientIP(multiInternal); got != "198.51.100.77" {
		t.Fatalf("clientIP(multi-line XFF with internal tail) = %q, want 198.51.100.77", got)
	}

	// Untrusted public peer must ignore multi-line X-Forwarded-For completely.
	untrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	untrusted.RemoteAddr = "198.51.100.88:5555"
	untrusted.Header.Add("X-Forwarded-For", "192.0.2.1")
	untrusted.Header.Add("X-Forwarded-For", "203.0.113.9")
	if got := clientIP(untrusted); got != "198.51.100.88" {
		t.Fatalf("clientIP(untrusted multi-line XFF) = %q, want 198.51.100.88", got)
	}

	// Single X-Forwarded-Host from trusted proxy is accepted; multiple conflicting header lines are rejected.
	oneFwd := httptest.NewRequest(http.MethodPost, "http://internal/api/rooms", nil)
	oneFwd.Host = "internal"
	oneFwd.RemoteAddr = "10.0.0.1:8080"
	oneFwd.Header.Add("X-Forwarded-Host", "quiz.example.test")
	if !isTrustedOriginHost(oneFwd, "https://quiz.example.test", nil) {
		t.Fatal("single X-Forwarded-Host from trusted proxy should be accepted")
	}

	twoFwd := httptest.NewRequest(http.MethodPost, "http://internal/api/rooms", nil)
	twoFwd.Host = "internal"
	twoFwd.RemoteAddr = "10.0.0.1:8080"
	twoFwd.Header.Add("X-Forwarded-Host", "evil.example.test")
	twoFwd.Header.Add("X-Forwarded-Host", "quiz.example.test")
	if isTrustedOriginHost(twoFwd, "https://evil.example.test", nil) {
		t.Fatal("conflicting multi-line X-Forwarded-Host must not trust spoofed header")
	}
	if isTrustedOriginHost(twoFwd, "https://quiz.example.test", nil) {
		t.Fatal("conflicting multi-line X-Forwarded-Host must be rejected as ambiguous")
	}
}

func TestExportRateLimitPreservedR67(t *testing.T) {
	srv, signer, _, room := setupTestServer(t)
	hostToken := signer.SignHost(room.Code)
	exportURL := srv.URL + "/api/rooms/" + room.Code + "/export.csv"

	doExport := func(xff string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, exportURL, nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+hostToken)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET export.csv: %v", err)
		}
		_ = resp.Body.Close()
		return resp
	}

	// Production exportLimiter remains strictly 20/min per IP.
	for i := 1; i <= 20; i++ {
		if resp := doExport("198.51.100.200"); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d status = %d, want 200", i, resp.StatusCode)
		}
	}
	limited := doExport("198.51.100.200")
	if limited.StatusCode != http.StatusTooManyRequests || limited.Header.Get("Retry-After") != "5" {
		t.Fatalf("21st request status=%d Retry-After=%q, want 429/5", limited.StatusCode, limited.Header.Get("Retry-After"))
	}
	// A distinct client IP is unaffected by the first IP's bucket exhaustion.
	if resp := doExport("203.0.113.200"); resp.StatusCode != http.StatusOK {
		t.Fatalf("distinct IP status = %d, want 200", resp.StatusCode)
	}
}

func TestGracefulShutdownAndContextCancelCleanupR67(t *testing.T) {
	signer, err := auth.NewSigner("r67-shutdown-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	player, err := room.JoinPlayer(context.Background(), "ShutdownPlayer")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}

	limit := int32(8)
	tracker := &wsConnTracker{limit: &limit}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", http.HandlerFunc(handleHealth))
	mux.Handle("GET /ws", handleWS(hub, signer, nil, tracker))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()

	srv := newHTTPServer(ln.Addr().String(), mux)
	if srv.ReadHeaderTimeout != 10*time.Second || srv.IdleTimeout != 120*time.Second || srv.MaxHeaderBytes != 64<<10 {
		t.Fatalf("unexpected server timeouts/limits: %+v", srv)
	}
	srv.BaseContext = func(net.Listener) context.Context { return baseCtx }

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsBase := "ws://" + ln.Addr().String() + "/ws?room=" + url.QueryEscape(room.Code)

	host := dialWSTestClient(t, wsCtx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	defer host.close()
	host.waitSync(t, wsCtx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "host lobby")

	pClient := dialWSTestClient(t, wsCtx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, player.ID)), nil)
	defer pClient.close()
	pClient.waitSync(t, wsCtx, func(m game.StateSyncMsg) bool { return m.Phase == game.PhaseLobby }, "player lobby")

	if got := tracker.active.Load(); got != 2 {
		t.Fatalf("active WS connections before shutdown = %d, want 2", got)
	}

	// Simulate main()'s SIGTERM shutdown sequence: cancel BaseContext, close hub, Shutdown server.
	baseCancel()
	hub.Close()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("srv.Shutdown: %v", err)
	}

	select {
	case err := <-serveDone:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("srv.Serve err = %v, want http.ErrServerClosed", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for srv.Serve exit")
	}

	for name, tc := range map[string]*wsTestClient{"host": host, "player": pClient} {
		select {
		case <-tc.doneCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for %s WS close on shutdown", name)
		}
	}
	waitWSActiveZero(t, tracker, 3*time.Second)

	// handleCreateRoom must not create a room or panic after hub.Close() / canceled context.
	canceledCtx, cancelReq := context.WithCancel(context.Background())
	cancelReq()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
	req = req.WithContext(canceledCtx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "")(rec, req)
	if rec.Code == http.StatusCreated {
		t.Fatalf("expected handleCreateRoom to fail on closed hub / canceled ctx, got 201 body=%s", rec.Body.String())
	}
}
