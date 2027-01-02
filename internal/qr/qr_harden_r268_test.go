package qr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR268HostPortLengthAndControlCharMatrix(t *testing.T) {
	t.Parallel()

	// Exact 253-byte hostname accepted; 254-byte hostname rejected.
	host253 := strings.Repeat("a", 240) + ".example.test"
	if len(host253) != 253 {
		t.Fatalf("setup len(host253)=%d, want 253", len(host253))
	}
	if got := sanitizeHost(strings.ToUpper(host253)); got != host253 {
		t.Fatalf("sanitizeHost(253) = %q, want %q", got, host253)
	}
	host254 := "a" + host253
	if got := sanitizeHost(host254); got != "" {
		t.Fatalf("sanitizeHost(254) = %q, want empty", got)
	}

	cases := []struct {
		in   string
		want string
	}{
		{"QUIZ.EXAMPLE.TEST.", "quiz.example.test."},
		{"QUIZ.EXAMPLE.TEST.:443", "quiz.example.test.:443"},
		{"[2001:DB8::A:1]:8443, evil.example.test", "[2001:db8::a:1]:8443"},
		{"[2001:0DB8::1]", "[2001:0db8::1]"},
		{"198.51.100.10:8080", "198.51.100.10:8080"},
		// Rejected malformed / obfuscated host and port values.
		{" , quiz.example.test", ""},
		{":8080", ""},
		{"[]:8080", ""},
		{"quiz.example.test :443", ""},
		{"quiz.example.test: 443", ""},
		{"quiz.example.test:65536", ""},
		{"quiz.example.test:000", ""},
		{"quiz.example.test:080", ""},
		{"[2001:db8::1]:00080", ""},
		{"quiz\v.example.test", ""},
		{"quiz\f.example.test", ""},
		{"quiz\xff.example.test", ""},
		{"quiz\u202e.example.test", ""},
		{"quiz\u200b.example.test", ""},
		{"quiz.example.test%00.evil.test", ""},
		{"quiz.example.test;x=1", ""},
	}
	for _, tc := range cases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL rejects uppercase encoded traversal, invalid ports, and >512 bytes; preserves path case.
	base256 := "https://QUIZ.EXAMPLE.TEST:443/" + strings.Repeat("Ab", 100)
	if got := sanitizePublicBaseURL(base256 + "/"); got != "https://quiz.example.test:443/"+strings.Repeat("Ab", 100) {
		t.Fatalf("sanitizePublicBaseURL valid case mismatch: %q", got)
	}
	base512 := "https://quiz.example.test/" + strings.Repeat("x", maxPublicBaseURLLen-len("https://quiz.example.test/"))
	if len(base512) != maxPublicBaseURLLen || sanitizePublicBaseURL(base512) != base512 {
		t.Fatalf("exact maxPublicBaseURLLen (%d) should be accepted", maxPublicBaseURLLen)
	}
	if sanitizePublicBaseURL(base512+"x") != "" {
		t.Fatal("maxPublicBaseURLLen+1 must be rejected")
	}
	for _, bad := range []string{
		"ftp://quiz.example.test/app",
		"https://quiz.example.test/a%2Eb",
		"https://quiz.example.test/a%2Fb",
		"https://quiz.example.test/a%5Cb",
		"https://quiz.example.test/a%0Ab",
		"https://quiz.example.test/a%0Db",
		"https://quiz.example.test/a%25b",
		"https://quiz.example.test/a;b",
		"https://quiz.example.test/a\\b",
		"https://quiz.example.test/a/../b",
		"https://quiz.example.test/a\xffb",
		"https://quiz.example.test:0443/app",
		"https://user@quiz.example.test/app",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}
}

func TestQRHardenR268NilRequestProxyPrecedenceAndIfNoneMatchEdges(t *testing.T) {
	t.Parallel()

	// nil request falls back to localhost or validated publicBaseURL.
	if got := JoinURL(nil, "", "  ab23cd "); got != "http://localhost/?room=AB23CD" {
		t.Fatalf("JoinURL(nil, empty) = %q", got)
	}
	if got := JoinURL(nil, "https://quiz.example.test/a/../b", "ab23cd"); got != "http://localhost/?room=AB23CD" {
		t.Fatalf("JoinURL(nil, invalid base) = %q", got)
	}

	// Multiple X-Forwarded-Proto header lines: first valid value wins for trusted proxy.
	reqMulti := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/AB23CD/qr", nil)
	reqMulti.RemoteAddr = "[::1]:443"
	reqMulti.Host = "INTERNAL.EXAMPLE.TEST:8080"
	reqMulti.Header.Add("X-Forwarded-Proto", "HTTPS")
	reqMulti.Header.Add("X-Forwarded-Proto", "http")
	reqMulti.Header.Add("X-Forwarded-Host", "QUIZ.EXAMPLE.TEST:443")
	reqMulti.Header.Add("X-Forwarded-Prefix", "/Quiz/")
	if got := JoinURL(reqMulti, "", "ab23cd"); got != "https://quiz.example.test:443/Quiz/?room=AB23CD" {
		t.Fatalf("trusted IPv6 loopback JoinURL = %q", got)
	}

	// Invalid publicBaseURL falls back cleanly to request host/proxy headers.
	if got := JoinURL(reqMulti, "https://quiz.example.test:0443/bad", "ab23cd"); got != "https://quiz.example.test:443/Quiz/?room=AB23CD" {
		t.Fatalf("invalid publicBaseURL fallback = %q", got)
	}

	// Untrusted TEST-NET-2 peer ignores all forwarded headers even when Host has uppercase port.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test:8080/api/rooms/AB23CD/qr", nil)
	reqUntrusted.RemoteAddr = "198.51.100.42:9999"
	reqUntrusted.Host = "QUIZ.EXAMPLE.TEST:8080"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test:443")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/evil")
	if got := JoinURL(reqUntrusted, "", "ab23cd"); got != "http://quiz.example.test:8080/?room=AB23CD" {
		t.Fatalf("untrusted JoinURL = %q", got)
	}

	// If-None-Match edge cases: lowercase weak prefix w/ rejected per RFC 9110; exact len cap boundary.
	etag := `"00112233445566778899aabbccddeeff"`
	if ifNoneMatchMatches("w/"+etag, etag) {
		t.Fatal("lowercase w/ weak prefix must not match")
	}
	if !ifNoneMatchMatches(` , , W/`+etag+` , `, etag) {
		t.Fatal("expected match with surrounding empty comma elements")
	}
	// Exact maxIfNoneMatchLen with padding spaces succeeds; +1 fails.
	padded := etag + strings.Repeat(" ", maxIfNoneMatchLen-len(etag))
	if !ifNoneMatchMatches(padded, etag) {
		t.Fatal("exact maxIfNoneMatchLen should match after TrimSpace")
	}
	if ifNoneMatchMatches(strings.Repeat("x", maxIfNoneMatchLen-len(etag))+","+etag, etag) {
		t.Fatal("header exceeding maxIfNoneMatchLen must return false")
	}
}

func TestQRHardenR268ConcurrentPortVariantsAndLRUEvictionRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")

	// Direct LRU eviction stress with mixed sizes and overwrites under -race.
	cache := newPNGLRUCacheWithByteLimit(4, 32)
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 40 {
				k := string(rune('a' + ((id + i) % 6)))
				cache.put(k, []byte(strings.Repeat("z", (i%10)+1)))
				_, _ = cache.get(k)
			}
		}(g)
	}

	hosts := []string{
		"QUIZ.EXAMPLE.TEST:443",
		"quiz.example.test:443",
		"QUIZ.EXAMPLE.TEST.:443",
		"[2001:DB8::1]:8443",
		"[2001:db8::1]:8443",
		"quiz.example.test:0443", // rejected -> falls back to r.Host
		"198.51.100.10:8080",
	}
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				host := hosts[(id+i)%len(hosts)]
				req := httptest.NewRequest(http.MethodGet, "http://fallback.example.test/api/rooms/"+room.Code+"/qr", nil)
				req.RemoteAddr = "127.0.0.1:443"
				req.Host = "fallback.example.test"
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-Forwarded-Host", host)
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("unexpected status %d for host %q", rec.Code, host)
				}
			}
		}(g)
	}
	wg.Wait()
}
