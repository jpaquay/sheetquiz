package qr

import (
	"bytes"
	"crypto/tls"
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

func r282QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R282 QR Quiz",
		ScoringMode: "standard",
		Questions: []sheets.QuestionSpec{
			{Index: 0, Type: sheets.QuestionTypeMCQ, Prompt: "Q?", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	}
}

func TestQRHardenR282SanitizeHostPrefixAndPublicBaseURLEdgeCases(t *testing.T) {
	// sanitizeHost boundaries.
	validHosts := map[string]string{
		"QUIZ.EXAMPLE, OTHER.EXAMPLE": "quiz.example",
		"[::1]:8080":                  "[::1]:8080",
		"[2001:DB8::1]:8443":          "[2001:db8::1]:8443",
		"\u00a0app.example:443\u00a0": "app.example:443",
		"quiz.example:65535":          "quiz.example:65535",
		"quiz.example:1":              "quiz.example:1",
	}
	for raw, want := range validHosts {
		if got := sanitizeHost(raw); got != want {
			t.Fatalf("sanitizeHost(%q) = %q, want %q", raw, got, want)
		}
	}
	invalidHosts := []string{
		"",
		strings.Repeat("a", 254),
		"quiz.example\xff",
		"quiz.example\u202e",
		"quiz\u2028.example",
		"quiz.example:",
		"[::1]:",
		"quiz.example:0",
		"quiz.example:65536",
		"quiz.example:00443",
		"quiz.example:+443",
		"quiz.example:-1",
		"user@quiz.example",
		"quiz.example/path",
		"quiz.example?x=1",
		"quiz.example#frag",
		"quiz.example;v=1",
		"quiz.example\\evil",
	}
	for _, raw := range invalidHosts {
		if got := sanitizeHost(raw); got != "" {
			t.Fatalf("sanitizeHost(%q) = %q, want empty", raw, got)
		}
	}

	// sanitizePrefix boundaries.
	exact128 := "/" + strings.Repeat("a", 127)
	if got := sanitizePrefix(exact128); got != exact128 {
		t.Fatalf("expected 128-byte prefix accepted, got len=%d", len(got))
	}
	if got := sanitizePrefix(exact128 + "b"); got != "" {
		t.Fatalf("expected 129-byte prefix rejected, got %q", got)
	}
	if got := sanitizePrefix("/app///"); got != "/app" {
		t.Fatalf("expected trailing slashes trimmed, got %q", got)
	}
	if got := sanitizePrefix("/////"); got != "" {
		t.Fatalf("expected slash-only prefix empty, got %q", got)
	}
	if got := sanitizePrefix("/quiz\xff, /ignored"); got != "/quiz\xff" {
		t.Fatalf("expected invalid UTF-8 preserved for fail-closed 400, got %q", got)
	}
	invalidPrefixes := []string{
		"no-slash",
		"//evil",
		"/a/../b",
		"/a/./b",
		"/a/.",
		"/a/./",
		"/a%2eb",
		"/a%2fb",
		"/a%5cb",
		"/a%00b",
		"/a%0ab",
		"/a%0db",
		"/a%25b",
		"/a;b",
		"/a?b",
		"/a#b",
		"/a@b",
		"/a\\b",
		"/a b",
		"/a\u200bb",
		"/a\u2028b",
		"/a\x00b",
	}
	for _, raw := range invalidPrefixes {
		if got := sanitizePrefix(raw); got != "" {
			t.Fatalf("sanitizePrefix(%q) = %q, want empty", raw, got)
		}
	}

	// sanitizePublicBaseURL boundaries.
	maxPath := strings.Repeat("p", maxPublicBaseURLLen-len("https://a.example/"))
	maxBase := "https://a.example/" + maxPath
	if got := sanitizePublicBaseURL(maxBase + "/"); got != maxBase {
		t.Fatalf("expected trailing slash trimmed before length cap, got len=%d", len(got))
	}
	if got := sanitizePublicBaseURL(maxBase + "x"); got != "" {
		t.Fatalf("expected base URL > %d rejected, got len=%d", maxPublicBaseURLLen, len(got))
	}
	if got := sanitizePublicBaseURL("HTTPS://QUIZ.EXAMPLE:8443/App/"); got != "https://quiz.example:8443/App" {
		t.Fatalf("unexpected canonicalized base URL: %q", got)
	}
	invalidBases := []string{
		"ftp://quiz.example",
		"https://@quiz.example",
		"https://u:p@quiz.example",
		"https://quiz.example?",
		"https://quiz.example?x=1",
		"https://quiz.example#top",
		"https://quiz.example/app%09tab",
		"https://quiz.example/app%2e%2e",
		"https://quiz.example/app%2fsub",
		"https://quiz.example/app%5csub",
		"https://quiz.example/app%00",
		"https://quiz.example/app%0a",
		"https://quiz.example/app%0d",
		"https://quiz.example/app%252e",
		"https://quiz.example/app;v=1",
		"https://quiz.example/app\\sub",
		"https://quiz.example/a/../b",
		"https://quiz.example/a/./b",
		"https://quiz.example/a/.",
		"https://quiz.example,evil.example",
	}
	for _, raw := range invalidBases {
		if got := sanitizePublicBaseURL(raw); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", raw, got)
		}
	}
}

func TestQRHardenR282JoinURLProxyTrustAndHeaderPrecedence(t *testing.T) {
	// Untrusted proxy ignores all X-Forwarded-* headers.
	untrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example/api/rooms/ABC/qr", nil)
	untrusted.RemoteAddr = "203.0.113.10:54321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-Host", "spoof.example")
	untrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(untrusted, "", " abc "); got != "http://quiz.example/?room=ABC" {
		t.Fatalf("untrusted proxy headers leaked: %q", got)
	}

	// Trusted loopback uses first X-Forwarded-Proto entry only; invalid first falls back.
	trustedBadProto := httptest.NewRequest(http.MethodGet, "http://quiz.example/api/rooms/ABC/qr", nil)
	trustedBadProto.RemoteAddr = "127.0.0.1:40000"
	trustedBadProto.Header.Set("X-Forwarded-Proto", "ftp, https")
	trustedBadProto.Header.Set("X-Forwarded-Host", "bad.example:99999")
	trustedBadProto.Header.Set("X-Forwarded-Prefix", "/sub/")
	if got := JoinURL(trustedBadProto, "", "ab&c=1"); got != "http://quiz.example/sub/?room=AB%26C%3D1" {
		t.Fatalf("unexpected fallback JoinURL: %q", got)
	}

	// Empty RemoteAddr treated as trusted; r.TLS overrides X-Forwarded-Proto: http.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://internal.example/qr", nil)
	tlsReq.RemoteAddr = ""
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.Host = "bad:0"
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	tlsReq.Header.Set("X-Forwarded-Host", "bad:0")
	if got := JoinURL(tlsReq, "", "xyz"); got != "https://localhost/?room=XYZ" {
		t.Fatalf("unexpected TLS+localhost JoinURL: %q", got)
	}

	// Case-equivalent base URLs share ETag; case-distinct path yields different ETag.
	e1 := computeETag(JoinURL(nil, "HTTPS://QUIZ.EXAMPLE/App/", "ab23"))
	e2 := computeETag(JoinURL(nil, "https://quiz.example/App", "AB23"))
	e3 := computeETag(JoinURL(nil, "https://quiz.example/app", "AB23"))
	if e1 != e2 || e1 == e3 {
		t.Fatalf("ETag canonicalization mismatch: e1=%s e2=%s e3=%s", e1, e2, e3)
	}
}

func TestQRHardenR282HandlerIfNoneMatchCacheAndMethodMatrix(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(r282QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Nil hub -> 503.
	nilH := Handler(nil, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	nilH(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for nil hub, got %d", rec.Code)
	}

	h := Handler(hub, "")
	// Unsupported methods -> 405 with Allow header.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		h(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("method %s: got code=%d allow=%q", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Invalid UTF-8 prefix -> 400 fail closed.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://quiz.example/api/rooms/"+room.Code+"/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.SetPathValue("code", room.Code)
	req.Header.Set("X-Forwarded-Prefix", "/quiz\xff")
	h(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid UTF-8 prefix, got %d", rec.Code)
	}

	// Code length > maxQRRoomCodeLen -> 404.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	req.SetPathValue("code", strings.Repeat("A", maxQRRoomCodeLen+1))
	h(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for long room code, got %d", rec.Code)
	}

	// Payload > 512 bytes -> 400 (valid base URL at 512 bytes + "/?room=XXXXXX" exceeds 512).
	longPrefixH := Handler(hub, "https://a.example/"+strings.Repeat("p", 494))
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	longPrefixH(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for oversized QR payload, got %d", rec.Code)
	}

	// Valid GET returns PNG with security & caching headers.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://quiz.example/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", strings.ToLower(room.Code))
	h(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected GET response: code=%d headers=%v", rec.Code, rec.Header())
	}
	pngSig := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}
	if !bytes.HasPrefix(rec.Body.Bytes(), pngSig) {
		t.Fatal("GET body is not a valid PNG")
	}
	etag := rec.Header().Get("ETag")

	// HEAD returns 200 empty body; HEAD with ETag returns 304.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, "http://quiz.example/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	h(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected HEAD response: code=%d len=%d ct=%q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Type"))
	}

	// If-None-Match edge matrix.
	if !ifNoneMatchMatches("*", etag) || !ifNoneMatchMatches("W/"+etag, etag) {
		t.Fatal("expected wildcard and weak ETag match")
	}
	if ifNoneMatchMatches("w/"+etag, etag) || ifNoneMatchMatches(`"other", *`, etag) {
		t.Fatal("lowercase w/ and list wildcard must not match")
	}
	tags31 := strings.Repeat(`"x",`, maxIfNoneMatchTags-1)
	if !ifNoneMatchMatches(tags31+etag, etag) {
		t.Fatal("expected 32nd tag to match")
	}
	tags32 := strings.Repeat(`"x",`, maxIfNoneMatchTags)
	if ifNoneMatchMatches(tags32+etag, etag) {
		t.Fatal("expected 33rd tag to be rejected by tag limit")
	}
	padExact := etag + "," + strings.Repeat("a", maxIfNoneMatchLen-len(etag)-1)
	if !ifNoneMatchMatches(padExact, etag) {
		t.Fatal("expected exact maxIfNoneMatchLen header to match")
	}
	if ifNoneMatchMatches(padExact+"a", etag) {
		t.Fatal("expected maxIfNoneMatchLen+1 header to be rejected")
	}

	// LRU cache defaults, oversized rejection without clobbering, and update eviction.
	c := newPNGLRUCacheWithByteLimit(0, 0)
	if c.maxSize != maxQRCacheEntries || c.maxBytes != maxQRCacheBytes {
		t.Fatalf("unexpected cache defaults: size=%d bytes=%d", c.maxSize, c.maxBytes)
	}
	c2 := newPNGLRUCacheWithByteLimit(2, 10)
	c2.put("a", []byte("1234"))
	c2.put("b", []byte("1234"))
	c2.put("b", nil)               // ignored
	c2.put("b", make([]byte, 11))  // oversized ignored, must not clobber "b"
	c2.put("c", []byte("1234"))    // evicts "a" (LRU)
	c2.put("b", []byte("1234567")) // updates "b" from 4B -> 7B, evicts "c" (4+7=11>10)
	if _, ok := c2.get("a"); ok {
		t.Fatal("expected a evicted")
	}
	if _, ok := c2.get("c"); ok {
		t.Fatal("expected c evicted after b grew")
	}
	if v, ok := c2.get("b"); !ok || string(v) != "1234567" || c2.curBytes != 7 {
		t.Fatalf("unexpected b state: ok=%v val=%q curBytes=%d", ok, v, c2.curBytes)
	}
}

func TestQRHardenR282ConcurrentHandlerJoinURLAndCacheRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Hour)
	defer hub.Close()
	room, err := hub.CreateRoom(r282QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(4, 32)
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				method := http.MethodGet
				if i%3 == 0 {
					method = http.MethodHead
				}
				req := httptest.NewRequest(method, "http://quiz.example/api/rooms/"+room.Code+"/qr", nil)
				if id%2 == 0 {
					req.RemoteAddr = "127.0.0.1:9000"
					req.Header.Set("X-Forwarded-Prefix", fmt.Sprintf("/p%d", i%3))
				} else {
					req.RemoteAddr = "198.51.100.20:9000"
					req.Header.Set("X-Forwarded-Host", "untrusted.example")
				}
				req.SetPathValue("code", room.Code)
				if i%5 == 0 {
					req.Header.Set("If-None-Match", "*")
				}
				rec := httptest.NewRecorder()
				h(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", rec.Code)
				}
				_ = JoinURL(req, "", room.Code)

				key := fmt.Sprintf("k%d", i%6)
				cache.put(key, make([]byte, (i%12)+1))
				_, _ = cache.get(key)
				if i%7 == 0 {
					cache.put("oversize", make([]byte, 64))
				}
			}
		}(g)
	}
	wg.Wait()

	cache.mu.Lock()
	cur, maxB := cache.curBytes, cache.maxBytes
	cache.mu.Unlock()
	if cur < 0 || cur > maxB {
		t.Fatalf("cache byte accounting invariant violated: curBytes=%d maxBytes=%d", cur, maxB)
	}
}
