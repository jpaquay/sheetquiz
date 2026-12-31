package qr

import (
	"bytes"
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

func TestQREdgesR4SanitizationAndJoinURLMatrix(t *testing.T) {
	// Test sanitizeHost with various edge values
	hostCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"example.com", "example.com"},
		{" example.com, proxy.test ", "example.com"},
		{strings.Repeat("a", 254), ""},
		{strings.Repeat("a", 253), strings.Repeat("a", 253)},
		{"bad host/path", ""},
		{"bad\nhost", ""},
		{"host:8080", "host:8080"},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Fatalf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Test sanitizePrefix edge cases
	prefixCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"/", ""},
		{"/foo/", "/foo"},
		{"/foo/bar, /other", "/foo/bar"},
		{strings.Repeat("a", 129), ""},
		{"/foo/../bar", ""},
		{"/foo/%2e%2e/bar", ""},
		{"/foo\x00bar", ""},
	}
	for _, tc := range prefixCases {
		if got := sanitizePrefix(tc.in); got != tc.want {
			t.Fatalf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Test JoinURL with untrusted proxy vs trusted proxy
	req := httptest.NewRequest(http.MethodGet, "http://internal-host:8080/path", nil)
	req.RemoteAddr = "192.168.1.50:1234"
	req.Header.Set("X-Forwarded-Proto", "https, http")
	req.Header.Set("X-Forwarded-Host", "public.example.test")
	req.Header.Set("X-Forwarded-Prefix", "/quiz")

	got := JoinURL(req, "", "room123")
	want := "https://public.example.test/quiz/?room=ROOM123"
	if got != want {
		t.Fatalf("JoinURL trusted = %q, want %q", got, want)
	}

	// Untrusted remote addr should ignore X-Forwarded-* headers
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://direct-host:8080/path", nil)
	reqUntrusted.RemoteAddr = "8.8.8.8:1234"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("X-Forwarded-Host", "spoofed.example.test")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/spoof")

	gotUntrusted := JoinURL(reqUntrusted, "", "room456")
	wantUntrusted := "http://direct-host:8080/?room=ROOM456"
	if gotUntrusted != wantUntrusted {
		t.Fatalf("JoinURL untrusted = %q, want %q", gotUntrusted, wantUntrusted)
	}
}

func TestQREdgesR4LRUCacheLimitsAndEviction(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(2, 100)

	cache.put("k1", []byte("pngdata1"))
	cache.put("k2", []byte("pngdata2"))

	if v, ok := cache.get("k1"); !ok || !bytes.Equal(v, []byte("pngdata1")) {
		t.Fatalf("cache get k1 failed: ok=%v v=%s", ok, v)
	}

	cache.put("k3", []byte("pngdata3"))
	if _, ok := cache.get("k2"); ok {
		t.Fatal("expected k2 to be evicted")
	}

	cache.put("empty", nil)
	cache.put("huge", make([]byte, 200))
	if _, ok := cache.get("huge"); ok {
		t.Fatal("expected huge entry not to be cached")
	}

	c2 := newPNGLRUCacheWithByteLimit(0, 0)
	if c2.maxSize <= 0 || c2.maxBytes <= 0 {
		t.Fatalf("default cache bounds invalid: size=%d bytes=%d", c2.maxSize, c2.maxBytes)
	}
}

func TestQREdgesR4IfNoneMatchAndHandlerConcurrency(t *testing.T) {
	etag := `"abc123etag"`
	if !ifNoneMatchMatches("*", etag) {
		t.Fatal("ifNoneMatchMatches * failed")
	}
	if !ifNoneMatchMatches(`W/"abc123etag", "other"`, etag) {
		t.Fatal("ifNoneMatchMatches weak etag list failed")
	}
	if ifNoneMatchMatches(`"mismatch"`, etag) {
		t.Fatal("ifNoneMatchMatches should not match mismatch")
	}
	if ifNoneMatchMatches(strings.Repeat("a,", 50)+`"abc123etag"`, etag) {
		t.Fatal("ifNoneMatchMatches max tags bound failed")
	}
	if ifNoneMatchMatches(strings.Repeat("a", maxIfNoneMatchLen+1), etag) {
		t.Fatal("ifNoneMatchMatches max length bound failed")
	}

	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")

	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/api/rooms/BADROOM/qr", nil)
	req404.SetPathValue("code", "BADROOM")
	h.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("room not found status = %d, want 404", rec404.Code)
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			req.RemoteAddr = "127.0.0.1:8080"
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				errCh <- fmt.Errorf("goroutine %d status = %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
