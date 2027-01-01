package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestServerHardenR56ConfigHelpersAndRedirects(t *testing.T) {
	if got := validGAMeasurementID("  g-12345678  "); got != "G-12345678" {
		t.Fatalf("validGAMeasurementID = %q, want %q", got, "G-12345678")
	}
	if got := validGAMeasurementID("invalid"); got != "" {
		t.Fatalf("validGAMeasurementID(invalid) = %q, want empty", got)
	}

	if got := parseGAMeasurementID("   "); got != "" {
		t.Fatalf("parseGAMeasurementID(empty) = %q, want empty", got)
	}
	if got := parseGAMeasurementID("G-12345678"); got != "G-12345678" {
		t.Fatalf("parseGAMeasurementID = %q", got)
	}

	if got := validGACookieDomain(" .PLAYER.R56.LOCAL "); got != "player.r56.local" {
		t.Fatalf("validGACookieDomain = %q", got)
	}
	if got := validGACookieDomain("bad_domain"); got != "" {
		t.Fatalf("validGACookieDomain(bad) = %q", got)
	}

	if got := parseGACookieDomain(" "); got != "" {
		t.Fatalf("parseGACookieDomain(empty) = %q", got)
	}
	if got := parseGACookieDomain("player.r56.local"); got != "player.r56.local" {
		t.Fatalf("parseGACookieDomain = %q", got)
	}

	if !isLocalHTTPMode("http://localhost:8080", "http://r56.local") {
		t.Fatal("isLocalHTTPMode should be true for http URLs")
	}
	if isLocalHTTPMode("https://quiz.r56.local", "http://r56.local") {
		t.Fatal("isLocalHTTPMode should be false when https is present")
	}

	origins := allowedOriginPatterns("https://quiz.r56.local", "http://host.r56.local", "extra.r56.local,https://extra.r56.local/*")
	if len(origins) == 0 {
		t.Fatal("allowedOriginPatterns returned empty")
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/host/sub/page?q=1", nil)
	handleHostTrailingSlashRedirect(rec, req)
	if rec.Code != http.StatusMovedPermanently {
		t.Fatalf("redirect code = %d, want 301", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "../../host?q=1" {
		t.Fatalf("redirect location = %q, want %q", loc, "../../host?q=1")
	}

	warnIfEmptySessionSecret("  ")
	warnIfEmptySessionSecret("dummy-token-r56")

	srv := newHTTPServer(":8080", http.NewServeMux())
	if srv.Addr != ":8080" {
		t.Fatalf("newHTTPServer addr = %q", srv.Addr)
	}
}

func TestServerHardenR56ConcurrencyRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = validGAMeasurementID("G-12345678")
				_ = parseGAMeasurementID("G-999999")
				_ = validGACookieDomain("player.r56.local")
				_ = parseGACookieDomain(".player.r56.local")
				_ = isLocalHTTPMode("http://player.r56.local", "https://secure.r56.local")
				_ = allowedOriginPatterns("http://a.r56.local", "http://b.r56.local", "c.r56.local,d.r56.local")
			}
		}(i)
	}
	wg.Wait()
}
