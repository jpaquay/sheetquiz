package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR255SanitizeHostCanonicalPortAndControlRunes(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"quiz.example.test:1", "quiz.example.test:1"},
		{"quiz.example.test:80", "quiz.example.test:80"},
		{"quiz.example.test:443", "quiz.example.test:443"},
		{"quiz.example.test:65535", "quiz.example.test:65535"},
		{"[2001:db8::1]:8443", "[2001:db8::1]:8443"},
		{"quiz.example.test:0443", ""},
		{"quiz.example.test:080", ""},
		{"quiz.example.test:0080", ""},
		{"[2001:db8::1]:0443", ""},
		{"quiz.example.test:+80", ""},
		{"quiz.example.test:-1", ""},
		{"quiz.example.test:0", ""},
		{"quiz.example.test:65536", ""},
		{"quiz.example.test\u2028evil", ""},
		{"quiz.example.test\u2029evil", ""},
		{"quiz.example.test\u200b", ""},
		{"quiz.example.test\u0085evil", ""},
		{"quiz.example.test, ignored.example.test", "quiz.example.test"},
		{string([]byte{'a', 0xff, 'b'}), ""},
		{strings.Repeat("a", 240) + ".example.test", strings.Repeat("a", 240) + ".example.test"},
		{strings.Repeat("a", 241) + ".example.test", ""},
	}
	for _, tc := range cases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQRHardenR255SanitizePrefixAndPublicBaseURLEncodingBounds(t *testing.T) {
	badPrefixes := []string{
		"",
		"/",
		"///",
		"//evil.example.test",
		"relative/path",
		"/a/../b",
		"/a/./b",
		"/a/.",
		"/a/%2eb",
		"/a/%2Eb",
		"/a/%2fb",
		"/a/%5cb",
		"/a/%00b",
		"/a/%0ab",
		"/a/%0Db",
		"/a/%252e",
		"/a;b",
		"/a\\b",
		"/a?b",
		"/a#b",
		"/a@b",
		"/a\u2028b",
		"/" + strings.Repeat("p", 128),
	}
	for _, p := range badPrefixes {
		if got := sanitizePrefix(p); got != "" {
			t.Errorf("sanitizePrefix(%q) = %q, want empty", p, got)
		}
	}
	if got := sanitizePrefix("/" + strings.Repeat("p", 127)); len(got) != 128 {
		t.Fatalf("128-byte prefix len = %d, want 128", len(got))
	}
	// Invalid UTF-8 prefix is preserved by sanitizePrefix so Handler fails closed with 400.
	badUTF8 := "/app/" + string([]byte{0xff, 0xfe})
	if got := sanitizePrefix(badUTF8); got != badUTF8 {
		t.Fatalf("sanitizePrefix(badUTF8) = %q, want preserved for Handler 400", got)
	}

	badBases := []string{
		"https://quiz.example.test?",
		"https://quiz.example.test:0443/app",
		"ftp://quiz.example.test",
		"javascript:alert(1)",
		"https://user:pass@quiz.example.test",
		"https://quiz.example.test/app?x=1",
		"https://quiz.example.test/app#frag",
		"https://quiz.example.test/app/%252e%252e",
		"https://quiz.example.test/app/.",
		"https://quiz.example.test/app;v=1",
		"https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen),
	}
	for _, b := range badBases {
		if got := sanitizePublicBaseURL(b); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", b, got)
		}
	}
	if got := sanitizePublicBaseURL("  https://quiz.example.test/play/// "); got != "https://quiz.example.test/play" {
		t.Fatalf("sanitizePublicBaseURL valid = %q", got)
	}
}

func TestQRHardenR255JoinURLPrecedenceAndSchemeFallback(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ab12/qr", nil)
	req.RemoteAddr = "100.64.0.1:8080"
	req.Host = "internal:8080"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "edge.example.test")
	req.Header.Set("X-Forwarded-Prefix", "/quiz")

	if got := JoinURL(req, "https://public.example.test/base/", " ab 12 "); got != "https://public.example.test/base/?room=AB+12" {
		t.Fatalf("publicBaseURL override = %q", got)
	}
	// Invalid publicBaseURL falls back to request headers.
	if got := JoinURL(req, "https://quiz.example.test:0443/bad", "ab12"); got != "https://edge.example.test/quiz/?room=AB12" {
		t.Fatalf("invalid publicBaseURL fallback = %q", got)
	}

	// TLS always forces https even when trusted proxy says http.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://internal:8443/", nil)
	tlsReq.RemoteAddr = "127.0.0.1:1234"
	tlsReq.Host = "internal:8443"
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	if got := JoinURL(tlsReq, "", "rm1"); got != "https://internal:8443/?room=RM1" {
		t.Fatalf("TLS override = %q", got)
	}

	// CGNAT boundary checks.
	for _, tc := range []struct {
		addr string
		want string
	}{
		{"100.64.0.1:1234", "https://edge.example.test/quiz/?room=RM1"},
		{"100.127.255.254:1234", "https://edge.example.test/quiz/?room=RM1"},
		{"100.63.255.255:1234", "http://internal:8080/?room=RM1"},
		{"100.128.0.1:1234", "http://internal:8080/?room=RM1"},
		{"203.0.113.55:9000", "http://internal:8080/?room=RM1"},
	} {
		r := req.Clone(context.Background())
		r.RemoteAddr = tc.addr
		if got := JoinURL(r, "", "rm1"); got != tc.want {
			t.Errorf("JoinURL(%s) = %q, want %q", tc.addr, got, tc.want)
		}
	}

	if got := JoinURL(nil, "", "rm1"); got != "http://localhost/?room=RM1" {
		t.Fatalf("nil req JoinURL = %q", got)
	}
}

func TestQRHardenR255ETagIfNoneMatchAndLRUCacheByteAndOrderBounds(t *testing.T) {
	etag := computeETag("https://quiz.example.test/?room=R255")
	// Exact tag limit: index 31 matches, index 32 does not.
	tags32 := make([]string, maxIfNoneMatchTags)
	for i := range tags32 {
		tags32[i] = `"miss"`
	}
	tags32[maxIfNoneMatchTags-1] = "W/" + etag
	if !ifNoneMatchMatches(strings.Join(tags32, ","), etag) {
		t.Fatal("expected tag at index 31 to match")
	}
	tags33 := append([]string{`"miss"`}, tags32...)
	if ifNoneMatchMatches(strings.Join(tags33, ","), etag) {
		t.Fatal("tag beyond maxIfNoneMatchTags must not match")
	}
	if ifNoneMatchMatches(strings.Repeat(`"x",`, (maxIfNoneMatchLen/4)+2)+etag, etag) {
		t.Fatal("oversized If-None-Match must not match")
	}
	if !ifNoneMatchMatches("*", etag) || ifNoneMatchMatches("", etag) || ifNoneMatchMatches("*", "") {
		t.Fatal("If-None-Match wildcard/empty invariant violated")
	}

	// LRU byte budget, update-in-place grow/shrink, and oversized/empty rejection.
	c := newPNGLRUCacheWithByteLimit(0, 0)
	if c.maxSize != maxQRCacheEntries || c.maxBytes != maxQRCacheBytes {
		t.Fatalf("unexpected default cache limits: size=%d bytes=%d", c.maxSize, c.maxBytes)
	}
	c = newPNGLRUCacheWithByteLimit(3, 10)
	c.put("a", []byte("1234"))
	c.put("b", []byte("1234"))
	c.put("empty", nil)
	c.put("too-big", make([]byte, 11))
	if len(c.entries) != 2 || c.curBytes != 8 {
		t.Fatalf("after invalid puts: entries=%d curBytes=%d", len(c.entries), c.curBytes)
	}
	// Access "a" so "b" is LRU, then grow "a" to 8 bytes -> "b" must be evicted.
	if _, ok := c.get("a"); !ok {
		t.Fatal("missing a")
	}
	c.put("a", []byte("12345678"))
	if _, ok := c.get("b"); ok {
		t.Fatal("expected b evicted when a grew")
	}
	if c.curBytes != 8 {
		t.Fatalf("curBytes = %d, want 8", c.curBytes)
	}
	// Shrink "a" to 2 bytes, allowing "c" (8 bytes) without evicting "a".
	c.put("a", []byte("12"))
	c.put("c", []byte("12345678"))
	if _, okA := c.get("a"); !okA {
		t.Fatal("expected shrunk a retained")
	}
	if _, okC := c.get("c"); !okC {
		t.Fatal("expected c inserted")
	}
	if c.curBytes != 10 {
		t.Fatalf("curBytes = %d, want 10", c.curBytes)
	}
}

func TestQRHardenR255HandlerStatusCodesAndConcurrentChurnRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	// POST -> 405
	postRec := httptest.NewRecorder()
	h(postRec, httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil))
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST status=%d Allow=%q", postRec.Code, postRec.Header().Get("Allow"))
	}
	// nil hub -> 503
	nilRec := httptest.NewRecorder()
	Handler(nil, "")(nilRec, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub status=%d, want 503", nilRec.Code)
	}

	// Oversized/empty room code -> 404.
	for _, code := range []string{"", strings.Repeat("A", maxQRRoomCodeLen+1), "NOPE"} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		req.SetPathValue("code", code)
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("code=%q status=%d, want 404", code, rec.Code)
		}
	}

	// Invalid UTF-8 X-Forwarded-Prefix from trusted proxy -> 400.
	badUTF8Req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/"+room.Code+"/qr", nil)
	badUTF8Req.SetPathValue("code", room.Code)
	badUTF8Req.RemoteAddr = "127.0.0.1:8080"
	badUTF8Req.Host = "internal:8080"
	badUTF8Req.Header.Set("X-Forwarded-Prefix", "/p/"+string([]byte{0xff, 0xfe}))
	badUTF8Rec := httptest.NewRecorder()
	h(badUTF8Rec, badUTF8Req)
	if badUTF8Rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 prefix status=%d, want 400", badUTF8Rec.Code)
	}

	// Canceled context on cache miss returns without PNG.
	missCtx, cancelMiss := context.WithCancel(context.Background())
	cancelMiss()
	missReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil).WithContext(missCtx)
	missReq.SetPathValue("code", room.Code)
	missReq.Host = "quiz.example.test"
	missRec := httptest.NewRecorder()
	h(missRec, missReq)
	if missRec.Body.Len() != 0 {
		t.Fatalf("canceled miss wrote %d bytes", missRec.Body.Len())
	}

	// Warm cache via GET, then HEAD 200, GET 304, HEAD 304, and canceled cache hit.
	getReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	getReq.SetPathValue("code", room.Code)
	getReq.Host = "quiz.example.test"
	getRec := httptest.NewRecorder()
	h(getRec, getReq)
	if getRec.Code != http.StatusOK || getRec.Header().Get("Content-Type") != "image/png" || getRec.Body.Len() == 0 {
		t.Fatalf("GET status=%d ct=%q len=%d", getRec.Code, getRec.Header().Get("Content-Type"), getRec.Body.Len())
	}
	etag := getRec.Header().Get("ETag")
	if etag == "" || getRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing ETag or nosniff: %v", getRec.Header())
	}

	headReq := httptest.NewRequest(http.MethodHead, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	headReq.SetPathValue("code", room.Code)
	headReq.Host = "quiz.example.test"
	headRec := httptest.NewRecorder()
	h(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD status=%d len=%d ct=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Type"))
	}

	condReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	condReq.SetPathValue("code", room.Code)
	condReq.Host = "quiz.example.test"
	condReq.Header.Set("If-None-Match", "W/"+etag)
	condRec := httptest.NewRecorder()
	h(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status=%d, want 304", condRec.Code)
	}

	// Concurrent handler + direct LRU cache race.
	cache := newPNGLRUCacheWithByteLimit(8, 256)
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
				r := httptest.NewRequest(method, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
				r.SetPathValue("code", room.Code)
				r.RemoteAddr = "100.64.0.2:8080"
				r.Host = "internal:8080"
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("X-Forwarded-Host", "edge.example.test")
				r.Header.Set("X-Forwarded-Prefix", "/p"+string(rune('0'+(id+i)%4)))
				if i%4 == 0 {
					r.Header.Set("If-None-Match", "*")
				}
				h(httptest.NewRecorder(), r)

				key := string(rune('a' + (id+i)%12))
				cache.put(key, make([]byte, (i%32)+1))
				_, _ = cache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
