package qr

import (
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

func TestQRHardenR270PrefixBoundariesAndInvalidUTF8FailClosed(t *testing.T) {
	t.Parallel()

	// Exact 128-byte prefix accepted; 129-byte dropped.
	p128 := "/" + strings.Repeat("p", 127)
	if len(p128) != 128 || sanitizePrefix(p128) != p128 {
		t.Fatalf("128-byte prefix should be accepted, got %q", sanitizePrefix(p128))
	}
	if got := sanitizePrefix(p128 + "x"); got != "" {
		t.Fatalf("129-byte prefix should be dropped, got %q", got)
	}

	// Trailing slashes trimmed; comma list selects first element.
	if got := sanitizePrefix(" /quiz/sub/// , /other "); got != "/quiz/sub" {
		t.Fatalf("sanitizePrefix trim/comma = %q, want /quiz/sub", got)
	}

	for _, bad := range []string{
		"",
		"/",
		"no-leading-slash",
		"//double",
		"/a/../b",
		"/a/./b",
		"/a/.",
		"/a%2eb",
		"/a%2Eb",
		"/a%2fb",
		"/a%5cb",
		"/a%00b",
		"/a%0ab",
		"/a%0db",
		"/a%25b",
		"/a\\b",
		"/a?b",
		"/a#b",
		"/a@b",
		"/a;b",
		"/a b",
		"/a\u200bb",
		"/a\u2028b",
		"/a\u2029b",
		"/a\x07b",
	} {
		if got := sanitizePrefix(bad); got != "" {
			t.Errorf("sanitizePrefix(%q) = %q, want empty", bad, got)
		}
	}

	// Trusted proxy with invalid UTF-8 prefix must fail closed with 400; untrusted peer ignores it -> 200.
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")

	reqTrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqTrusted.RemoteAddr = "127.0.0.1:443"
	reqTrusted.Host = "quiz.example.test"
	reqTrusted.Header.Set("X-Forwarded-Prefix", "/bad\xffprefix")
	reqTrusted.SetPathValue("code", room.Code)
	recTrusted := httptest.NewRecorder()
	h.ServeHTTP(recTrusted, reqTrusted)
	if recTrusted.Code != http.StatusBadRequest {
		t.Fatalf("trusted invalid UTF-8 prefix status = %d, want 400", recTrusted.Code)
	}

	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqUntrusted.RemoteAddr = "198.51.100.88:1234"
	reqUntrusted.Host = "quiz.example.test"
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/bad\xffprefix")
	reqUntrusted.SetPathValue("code", room.Code)
	recUntrusted := httptest.NewRecorder()
	h.ServeHTTP(recUntrusted, reqUntrusted)
	if recUntrusted.Code != http.StatusOK {
		t.Fatalf("untrusted invalid UTF-8 prefix status = %d, want 200", recUntrusted.Code)
	}
}

func TestQRHardenR270PublicBaseURLSchemeAndProxyDowngrade(t *testing.T) {
	t.Parallel()

	// Canonicalizes scheme & host to lowercase while preserving path case.
	if got := sanitizePublicBaseURL("HTTPS://QUIZ.EXAMPLE.TEST:443/QuizApp///"); got != "https://quiz.example.test:443/QuizApp" {
		t.Fatalf("sanitizePublicBaseURL canonical = %q", got)
	}
	for _, bad := range []string{
		"https://quiz.example.test?",
		"https://quiz.example.test#frag",
		"https://quiz.example.test/a/./b",
		"https://quiz.example.test/a/.",
		"https://quiz.example.test/a\u200bb",
		"https://quiz.example.test/a\u2028b",
		"ws://quiz.example.test",
		"javascript:alert(1)",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}

	// TLS request must NOT downgrade to http even when trusted proxy sends X-Forwarded-Proto: http.
	reqTLS := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/AB12CD/qr", nil)
	reqTLS.RemoteAddr = "127.0.0.1:443"
	reqTLS.Host = "quiz.example.test"
	reqTLS.Header.Set("X-Forwarded-Proto", "http")
	if got := JoinURL(reqTLS, "", "ab12cd"); got != "https://quiz.example.test/?room=AB12CD" {
		t.Fatalf("TLS downgrade prevented failed: %q", got)
	}

	// Trusted proxy with invalid X-Forwarded-Proto falls back to http.
	reqBadProto := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/AB12CD/qr", nil)
	reqBadProto.RemoteAddr = "127.0.0.1:8080"
	reqBadProto.Host = "quiz.example.test"
	reqBadProto.Header.Set("X-Forwarded-Proto", "ftp")
	if got := JoinURL(reqBadProto, "", "ab12cd"); got != "http://quiz.example.test/?room=AB12CD" {
		t.Fatalf("invalid proto fallback = %q", got)
	}

	// Empty RemoteAddr treated as trusted proxy (consistent with auth.IsHTTPS).
	reqEmptyRemote := httptest.NewRequest(http.MethodGet, "http://internal/api/rooms/AB12CD/qr", nil)
	reqEmptyRemote.RemoteAddr = ""
	reqEmptyRemote.Host = "internal"
	reqEmptyRemote.Header.Set("X-Forwarded-Proto", "https")
	reqEmptyRemote.Header.Set("X-Forwarded-Host", "pub.example.test, other.example.test")
	reqEmptyRemote.Header.Set("X-Forwarded-Prefix", "/play/")
	if got := JoinURL(reqEmptyRemote, "", "ab12cd"); got != "https://pub.example.test/play/?room=AB12CD" {
		t.Fatalf("empty RemoteAddr JoinURL = %q", got)
	}

	// Payload exceeding maxQRPayloadBytes (512 bytes) fails closed with 400.
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	longBase := "https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen-len("https://quiz.example.test/"))
	h := Handler(hub, longBase)
	reqLong := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqLong.SetPathValue("code", room.Code)
	recLong := httptest.NewRecorder()
	h.ServeHTTP(recLong, reqLong)
	if recLong.Code != http.StatusBadRequest {
		t.Fatalf("oversized QR payload status = %d, want 400", recLong.Code)
	}
}

func TestQRHardenR270HandlerMethodsHeadersETagAndCacheBounds(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Nil hub -> 503.
	nilH := Handler(nil, "https://quiz.example.test")
	rNil := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	rNil.SetPathValue("code", room.Code)
	recNil := httptest.NewRecorder()
	nilH.ServeHTTP(recNil, rNil)
	if recNil.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub status = %d, want 503", recNil.Code)
	}

	h := Handler(hub, "https://quiz.example.test")

	// Disallowed methods -> 405 with Allow: GET, HEAD.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s status=%d Allow=%q, want 405 Allow: GET, HEAD", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Empty, >32-char, and unknown room codes -> 404.
	for _, badCode := range []string{"", "   ", strings.Repeat("A", maxQRRoomCodeLen+1), "ZZZZZZ"} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/bad/qr", nil)
		req.SetPathValue("code", badCode)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("code=%q status=%d, want 404", badCode, rec.Code)
		}
	}

	// HEAD returns headers and empty body.
	rHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	rHead.SetPathValue("code", room.Code)
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, rHead)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d bodyLen=%d", recHead.Code, recHead.Body.Len())
	}
	if recHead.Header().Get("Content-Type") != "image/png" ||
		recHead.Header().Get("X-Content-Type-Options") != "nosniff" ||
		recHead.Header().Get("Cache-Control") != "public, max-age=3600" ||
		recHead.Header().Get("Vary") != "Host, X-Forwarded-Host, X-Forwarded-Proto, X-Forwarded-Prefix" {
		t.Fatalf("unexpected HEAD headers: %v", recHead.Header())
	}
	etag := recHead.Header().Get("ETag")

	// maxIfNoneMatchTags cap: index 31 matches, index 32 does not.
	dummies31 := make([]string, maxIfNoneMatchTags-1)
	for i := range dummies31 {
		dummies31[i] = fmt.Sprintf(`"%02x"`, i)
	}
	if !ifNoneMatchMatches(strings.Join(dummies31, ",")+","+etag, etag) {
		t.Fatal("ETag at index 31 (within cap) must match")
	}
	dummies32 := append(dummies31, `"ff"`)
	if ifNoneMatchMatches(strings.Join(dummies32, ",")+","+etag, etag) {
		t.Fatal("ETag at index 32 (past cap) must not match")
	}

	// Wildcard If-None-Match -> 304.
	rStar := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	rStar.SetPathValue("code", room.Code)
	rStar.Header.Set("If-None-Match", "*")
	recStar := httptest.NewRecorder()
	h.ServeHTTP(recStar, rStar)
	if recStar.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match * status = %d, want 304", recStar.Code)
	}

	// Direct pngLRUCache invariants: empty/oversized rejected, overwrite updates curBytes, LRU order respected.
	c := newPNGLRUCacheWithByteLimit(3, 10)
	c.put("empty", nil)
	c.put("too-big", make([]byte, 11))
	if len(c.entries) != 0 || c.curBytes != 0 {
		t.Fatalf("invalid entries stored: len=%d bytes=%d", len(c.entries), c.curBytes)
	}
	c.put("a", []byte("1234"))
	c.put("b", []byte("1234"))
	_, _ = c.get("a")            // "a" becomes MRU, "b" is LRU
	c.put("b", []byte("123456")) // curBytes=10, "b" now MRU, "a" LRU
	if c.curBytes != 10 {
		t.Fatalf("curBytes after overwrite = %d, want 10", c.curBytes)
	}
	c.put("c", []byte("12")) // exceeds maxBytes=10 -> evicts LRU "a"
	if _, ok := c.get("a"); ok {
		t.Fatal("LRU entry 'a' should have been evicted")
	}
	if _, ok := c.get("b"); !ok {
		t.Fatal("MRU entry 'b' should remain cached")
	}
}

func TestQRHardenR270ConcurrentHandlerAndCacheRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	r1, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom r1: %v", err)
	}
	r2, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom r2: %v", err)
	}
	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(4, 24)
	codes := []string{r1.Code, r2.Code}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				code := codes[(id+i)%len(codes)]
				method := http.MethodGet
				if i%3 == 0 {
					method = http.MethodHead
				}
				req := httptest.NewRequest(method, "http://quiz.example.test/api/rooms/"+code+"/qr", nil)
				req.SetPathValue("code", code)
				req.RemoteAddr = "127.0.0.1:443"
				req.Host = "quiz.example.test"
				want := http.StatusOK
				if i%7 == 0 {
					req.Header.Set("X-Forwarded-Prefix", "/bad\xff")
					want = http.StatusBadRequest
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != want {
					t.Errorf("code=%s method=%s status=%d want %d", code, method, rec.Code, want)
				}

				k := fmt.Sprintf("k%d", (id+i)%6)
				cache.put(k, []byte(strings.Repeat("q", (i%8)+1)))
				_, _ = cache.get(k)
			}
		}(g)
	}
	wg.Wait()
}
