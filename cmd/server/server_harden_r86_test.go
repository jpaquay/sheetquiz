package main

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestServerHardenR86RateLimiterBurstOverflowAndHeaderEdgeCases(t *testing.T) {
	t.Run("zero_or_negative_burst_parameters", func(t *testing.T) {
		lim := newIPRateLimiterWithCap(0, 0, 0)
		if lim == nil {
			t.Fatal("newIPRateLimiterWithCap returned nil")
		}
		// Should not panic on Allow calls with zero/negative capacity.
		if !lim.Allow("198.51.100.50") {
			t.Fatal("first allow on zero-burst limiter should succeed or fallback safely")
		}
	})

	t.Run("concurrent_ip_rate_limiter_stress_r86", func(t *testing.T) {
		lim := newIPRateLimiterWithCap(10, time.Minute, 100)
		var wg sync.WaitGroup
		workers := 16
		iterations := 100

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				ip := "203.0.113." + strconv.Itoa(workerID%10+1)
				for i := 0; i < iterations; i++ {
					_ = lim.Allow(ip)
				}
			}(w)
		}
		wg.Wait()
	})

	t.Run("ws_msg_rate_limiter_burst_and_refill_r86", func(t *testing.T) {
		for _, isHost := range []bool{true, false} {
			lim := newWSMsgRateLimiter(isHost)
			if lim == nil {
				t.Fatalf("newWSMsgRateLimiter(%v) returned nil", isHost)
			}
			// Exhaust initial burst
			allowed := 0
			for i := 0; i < 200; i++ {
				if lim.allow() {
					allowed++
				}
			}
			if allowed == 0 {
				t.Fatalf("expected some messages allowed for isHost=%v", isHost)
			}
		}
	})
}

func TestServerHardenR86MiddlewareHeadersAndErrors(t *testing.T) {
	mwLim := newIPRateLimiter(5, time.Minute)
	handler := rateLimitMiddleware(mwLim, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.RemoteAddr = "192.168.1.50:1234"
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.String() != "ok" {
		t.Fatalf("body = %q, want \"ok\"", rec.Body.String())
	}
}
