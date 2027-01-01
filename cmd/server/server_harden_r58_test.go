package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestServerHardenR58Edges(t *testing.T) {
	if got := validGAMeasurementID("G-R58TEST1"); got != "G-R58TEST1" {
		t.Fatalf("validGAMeasurementID = %q", got)
	}
	if got := parseGAMeasurementID("G-R58TEST1"); got != "G-R58TEST1" {
		t.Fatalf("parseGAMeasurementID = %q", got)
	}

	if got := validGACookieDomain("player.r58.local"); got != "player.r58.local" {
		t.Fatalf("validGACookieDomain = %q", got)
	}
	if got := parseGACookieDomain("player.r58.local"); got != "player.r58.local" {
		t.Fatalf("parseGACookieDomain = %q", got)
	}

	if !isLocalHTTPMode("http://localhost:8080", "") {
		t.Fatal("isLocalHTTPMode failed")
	}

	origins := allowedOriginPatterns("http://player.r58.local", "", "extra.r58.local")
	if len(origins) == 0 {
		t.Fatal("allowedOriginPatterns failed")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/host/room/sub", nil)
	handleHostTrailingSlashRedirect(rec, req)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("redirect code = %d", rec.Code)
	}

	store := buildStaticAssetStore([]byte("<html></html>"), nil)
	if store == nil || store.index == nil {
		t.Fatal("buildStaticAssetStore failed")
	}

	limiter := newWSMsgRateLimiter(true)
	if !limiter.allow() {
		t.Fatal("wsMsgRateLimiter allow failed")
	}

	msg, ok := decodeWSInbound([]byte(`{"type":"PING"}`))
	if !ok || msg.Type != "PING" {
		t.Fatal("decodeWSInbound failed")
	}
}

func TestServerHardenR58ConcurrencyRace(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				_ = validGAMeasurementID("G-R58TEST2")
				_ = parseGAMeasurementID("G-R58TEST2")
				_ = validGACookieDomain("player.r58.local")
				_ = parseGACookieDomain("player.r58.local")
				_ = isLocalHTTPMode("http://localhost", "https://example.com")
				_ = allowedOriginPatterns("http://a.r58.local", "http://b.r58.local", "c.r58.local")
			}
		}()
	}
	wg.Wait()
}
