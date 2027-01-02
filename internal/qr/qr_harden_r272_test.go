package qr

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR272HostIPv6AndLeadingZeroPortMatrix(t *testing.T) {
	t.Parallel()

	// Exact 253-byte host accepted; 254-byte rejected.
	h253 := strings.Repeat("a", 249) + ".com"
	if len(h253) != 253 || sanitizeHost(h253) != h253 {
		t.Fatalf("253-byte host rejected: %q", sanitizeHost(h253))
	}
	if got := sanitizeHost("x" + h253); got != "" {
		t.Fatalf("254-byte host accepted: %q", got)
	}

	valid := map[string]string{
		"EXAMPLE.ORG":        "example.org",
		"[::1]":              "[::1]",
		"[::1]:8080":         "[::1]:8080",
		"[2001:DB8::1]:443":  "[2001:db8::1]:443",
		"quiz.example.org:1": "quiz.example.org:1",
		"first.org, sec.org": "first.org",
	}
	for raw, want := range valid {
		if got := sanitizeHost(raw); got != want {
			t.Fatalf("sanitizeHost(%q) = %q, want %q", raw, got, want)
		}
	}

	invalid := []string{
		"",
		", example.org",
		"example.org:",
		"example.org:0",
		"example.org:080",
		"example.org:0001",
		"example.org:65536",
		"user@example.org",
		"example.org;x=1",
		"example.org\\bad",
		"example.org/path",
		"example.org?a=1",
		"example.org#frag",
		"[::1]:",
	}
	for _, raw := range invalid {
		if got := sanitizeHost(raw); got != "" {
			t.Fatalf("sanitizeHost(%q) = %q, want empty", raw, got)
		}
	}

	// Prefix edge cases: empty first comma element drops; hidden segment allowed; dot segments & %25 rejected.
	if got := sanitizePrefix(", /sub"); got != "" {
		t.Fatalf("sanitizePrefix empty first comma element = %q, want empty", got)
	}
	if got := sanitizePrefix("/api/.hidden"); got != "/api/.hidden" {
		t.Fatalf("sanitizePrefix hidden segment = %q, want /api/.hidden", got)
	}
	for _, bad := range []string{"/api/./v1", "/api/.", "/api/..", "/api/%252e%252e", "/api/foo;bar"} {
		if got := sanitizePrefix(bad); got != "" {
			t.Fatalf("sanitizePrefix(%q) = %q, want empty", bad, got)
		}
	}
}

func TestQRHardenR272PublicBaseURLCanonicalizationAndForceQuery(t *testing.T) {
	t.Parallel()

	if got := sanitizePublicBaseURL("HTTPS://EXAMPLE.ORG:443/Quiz///"); got != "https://example.org:443/Quiz" {
		t.Fatalf("canonicalized publicBaseURL = %q", got)
	}

	// Exact 512-byte boundary accepted; 513-byte rejected.
	base := "https://example.org/"
	u512 := base + strings.Repeat("p", maxPublicBaseURLLen-len(base))
	if len(u512) != maxPublicBaseURLLen || sanitizePublicBaseURL(u512) != u512 {
		t.Fatalf("512-byte publicBaseURL should be accepted")
	}
	if got := sanitizePublicBaseURL(u512 + "x"); got != "" {
		t.Fatalf("513-byte publicBaseURL should be rejected, got %q", got)
	}

	for _, bad := range []string{
		"https://example.org?",
		"https://example.org?a=1",
		"https://example.org#frag",
		"https://user:pass@example.org",
		"javascript:alert(1)",
		"ftp://example.org",
		"file:///etc/passwd",
		"https://example.org/a%25b",
		"https://example.org/a;b",
		"https://example.org/a\\b",
		"https://example.org:080/app",
		"https://example.org/a/../b",
		"https://example.org/a/.",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}

	// Empty first element of X-Forwarded-Proto falls back instead of adopting second element.
	req := httptest.NewRequest(http.MethodGet, "http://internal.example/api/rooms/ABCD/qr", nil)
	req.Host = "internal.example"
	req.RemoteAddr = ""
	req.Header.Set("X-Forwarded-Proto", " , https")
	req.Header.Set("X-Forwarded-Prefix", "/quiz")
	if got := JoinURL(req, "", "abcd"); got != "http://internal.example/quiz/?room=ABCD" {
		t.Fatalf("empty first X-Forwarded-Proto = %q", got)
	}

	// Untrusted public peer IP must ignore all forwarded headers.
	untrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.org/api/rooms/ABCD/qr", nil)
	untrusted.Host = "quiz.example.org"
	untrusted.RemoteAddr = "198.51.100.10:54321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-Host", "evil.example.org")
	untrusted.Header.Set("X-Forwarded-Prefix", "/evil")
	if got := JoinURL(untrusted, "", "abcd"); got != "http://quiz.example.org/?room=ABCD" {
		t.Fatalf("untrusted peer forwarded headers leaked: %q", got)
	}

	// Explicit valid publicBaseURL overrides request headers entirely.
	if got := JoinURL(untrusted, "HTTPS://PUBLIC.EXAMPLE.ORG/App/", " abcd "); got != "https://public.example.org/App/?room=ABCD" {
		t.Fatalf("publicBaseURL override = %q", got)
	}
}

func TestQRHardenR272IfNoneMatchExactBoundsAndCacheUpdateEviction(t *testing.T) {
	t.Parallel()

	etag := `"0123456789abcdef0123456789abcdef"`
	if !ifNoneMatchMatches("*", etag) {
		t.Fatal("wildcard * should match")
	}
	if !ifNoneMatchMatches("W/"+etag, etag) {
		t.Fatal("weak W/ prefix should match")
	}
	if ifNoneMatchMatches("w/"+etag, etag) {
		t.Fatal("lowercase w/ prefix must not match per RFC")
	}
	if ifNoneMatchMatches("", etag) || ifNoneMatchMatches(etag, "") {
		t.Fatal("empty header or etag must not match")
	}

	// Tag #32 matches; tag #33 is beyond maxIfNoneMatchTags.
	tags31 := make([]string, maxIfNoneMatchTags-1)
	for i := range tags31 {
		tags31[i] = fmt.Sprintf(`"tag%02d"`, i)
	}
	if !ifNoneMatchMatches(strings.Join(tags31, ",")+","+etag, etag) {
		t.Fatal("32nd etag should match")
	}
	tags32 := append(tags31, `"tag31"`)
	if ifNoneMatchMatches(strings.Join(tags32, ",")+","+etag, etag) {
		t.Fatal("33rd etag should exceed maxIfNoneMatchTags")
	}

	// Exact maxIfNoneMatchLen (4096) matches; 4097 rejected.
	padLen := maxIfNoneMatchLen - len(etag) - 1
	exact := strings.Repeat("x", padLen) + "," + etag
	if len(exact) != maxIfNoneMatchLen || !ifNoneMatchMatches(exact, etag) {
		t.Fatalf("exact maxIfNoneMatchLen (%d) should match", len(exact))
	}
	if ifNoneMatchMatches("x"+exact, etag) {
		t.Fatal("maxIfNoneMatchLen+1 should be rejected")
	}

	// pngLRUCache: zero/negative limits fall back to defaults.
	defaultCache := newPNGLRUCacheWithByteLimit(0, 0)
	if defaultCache.maxSize != maxQRCacheEntries || defaultCache.maxBytes != maxQRCacheBytes {
		t.Fatalf("unexpected default cache limits: size=%d bytes=%d", defaultCache.maxSize, defaultCache.maxBytes)
	}

	// Updating an existing entry with larger bytes evicts LRU entries cleanly.
	c := newPNGLRUCacheWithByteLimit(4, 10)
	c.put("k1", []byte("1111"))
	c.put("k2", []byte("2222"))
	// Empty put must not delete or overwrite k1.
	c.put("k1", nil)
	if v, ok := c.get("k1"); !ok || string(v) != "1111" {
		t.Fatalf("empty put corrupted k1: ok=%v val=%q", ok, v)
	}
	// Oversized put must be ignored without evicting existing entries.
	c.put("big", make([]byte, 11))
	if _, ok := c.get("k2"); !ok {
		t.Fatal("oversized put should not evict existing entries")
	}
	// k1 was touched by get, so k2 is LRU; growing k1 to 8 bytes must evict k2.
	c.put("k1", []byte("12345678"))
	if _, ok := c.get("k2"); ok {
		t.Fatal("expected k2 to be evicted after k1 grew")
	}
	if v, ok := c.get("k1"); !ok || len(v) != 8 || c.curBytes != 8 {
		t.Fatalf("unexpected cache state after grow: ok=%v len=%d curBytes=%d", ok, len(v), c.curBytes)
	}
}

func TestQRHardenR272CanceledContextAndConcurrentJoinURLCacheRace(t *testing.T) {
	t.Parallel()

	// Nil hub returns 503; non-GET/HEAD returns 405 with Allow header.
	nilHandler := Handler(nil, "")
	postReq := httptest.NewRequest(http.MethodPost, "/api/rooms/ABCD/qr", nil)
	postRec := httptest.NewRecorder()
	nilHandler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST got status=%d allow=%q", postRec.Code, postRec.Header().Get("Allow"))
	}
	getRec := httptest.NewRecorder()
	nilHandler.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/rooms/ABCD/qr", nil))
	if getRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub got status=%d, want 503", getRec.Code)
	}

	hub := game.NewHub(10*time.Minute, time.Minute)
	room, err := hub.CreateRoom(&sheets.QuizSpec{
		Title: "QR R272",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Prompt: "Q1", Type: sheets.QuestionTypeMCQ, Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	})
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	defer hub.Close()

	h := Handler(hub, "https://quiz.example.org")

	// Oversized room code returns 404.
	longReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	longReq.SetPathValue("code", strings.Repeat("A", maxQRRoomCodeLen+1))
	longRec := httptest.NewRecorder()
	h.ServeHTTP(longRec, longReq)
	if longRec.Code != http.StatusNotFound {
		t.Fatalf("oversized room code status=%d, want 404", longRec.Code)
	}

	// Already-canceled context on cache miss returns without writing PNG body.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(canceledCtx)
	cancelReq.SetPathValue("code", room.Code)
	cancelRec := httptest.NewRecorder()
	h.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Body.Len() != 0 {
		t.Fatalf("canceled cache miss wrote %d bytes, want 0", cancelRec.Body.Len())
	}

	// Subsequent live request generates and returns valid PNG with expected headers.
	okReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	okReq.SetPathValue("code", room.Code)
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || okRec.Header().Get("Content-Type") != "image/png" || okRec.Body.Len() == 0 {
		t.Fatalf("live QR request failed: code=%d ct=%q len=%d", okRec.Code, okRec.Header().Get("Content-Type"), okRec.Body.Len())
	}
	etag := okRec.Header().Get("ETag")

	// Concurrent Handler GET/HEAD/304/canceled + JoinURL + pngLRUCache race check.
	cache := newPNGLRUCacheWithByteLimit(8, 256)
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				var req *http.Request
				switch (id + i) % 4 {
				case 0:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
				case 1:
					req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
				case 2:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.Header.Set("If-None-Match", "W/"+etag)
				default:
					ctx, cfn := context.WithCancel(context.Background())
					cfn()
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
				}
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				_ = JoinURL(req, "", room.Code)
				key := fmt.Sprintf("k-%d", i%10)
				cache.put(key, make([]byte, (i%5+1)*16))
				_, _ = cache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
