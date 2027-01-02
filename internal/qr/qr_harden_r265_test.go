package qr

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR265InvalidUTF8PrefixFailsClosedAndPayloadCap(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")

	// Invalid UTF-8 in X-Forwarded-Prefix from trusted proxy passes sanitizePrefix and fails closed with 400.
	badPrefix := "/app/\xff\xfe"
	if got := sanitizePrefix(badPrefix); got != badPrefix {
		t.Fatalf("sanitizePrefix(%q) = %q, want preserved for Handler 400 check", badPrefix, got)
	}
	reqUTF8 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqUTF8.RemoteAddr = "127.0.0.1:443"
	reqUTF8.Host = "quiz.example.test"
	reqUTF8.SetPathValue("code", room.Code)
	reqUTF8.Header.Set("X-Forwarded-Prefix", badPrefix)
	recUTF8 := httptest.NewRecorder()
	h.ServeHTTP(recUTF8, reqUTF8)
	if recUTF8.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 prefix status = %d, want 400", recUTF8.Code)
	}

	// sanitizePrefix rejects traversal, encoded control chars, duplicate slashes, and over-length prefixes.
	for _, p := range []string{
		"//evil",
		"/../secret",
		"/a/./b",
		"/a/.",
		"/a%2e%2e/b",
		"/a%2Fb",
		"/a%5cb",
		"/a%00b",
		"/a%0ab",
		"/a%0db",
		"/a%25b",
		"/a;b",
		"/a?b",
		"/a#b",
		"/a\u200bb",
		"/a\u2028b",
		"/" + strings.Repeat("p", 128),
	} {
		if got := sanitizePrefix(p); got != "" {
			t.Errorf("sanitizePrefix(%q) = %q, want empty", p, got)
		}
	}

	// sanitizePrefix accepts valid nested path and strips trailing slashes; takes first comma element.
	if got := sanitizePrefix(" /quiz/live/// , /ignored "); got != "/quiz/live" {
		t.Fatalf("sanitizePrefix valid = %q, want /quiz/live", got)
	}

	// JoinURL enforces publicBaseURL priority, TLS downgrade protection, and untrusted proxy isolation.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqUntrusted.RemoteAddr = "198.51.100.12:8080"
	reqUntrusted.Host = "quiz.example.test"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	reqUntrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(reqUntrusted, "", " ab12 "); got != "http://quiz.example.test/?room=AB12" {
		t.Fatalf("untrusted JoinURL = %q", got)
	}

	reqTLS := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqTLS.TLS = &tls.ConnectionState{}
	reqTLS.RemoteAddr = "127.0.0.1:443"
	reqTLS.Host = "quiz.example.test"
	reqTLS.Header.Set("X-Forwarded-Proto", "http")
	reqTLS.Header.Set("X-Forwarded-Prefix", "/sub")
	if got := JoinURL(reqTLS, "", room.Code); !strings.HasPrefix(got, "https://quiz.example.test/sub/?room=") {
		t.Fatalf("TLS JoinURL downgraded or missing prefix: %q", got)
	}

	// Empty Host falls back to localhost.
	reqNoHost := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	reqNoHost.Host = ""
	if got := JoinURL(reqNoHost, "", "z9"); got != "http://localhost/?room=Z9" {
		t.Fatalf("empty host JoinURL = %q", got)
	}

	// Handler rejects nil hub (503), non-GET/HEAD (405), and oversized room code (404).
	recNil := httptest.NewRecorder()
	reqNil := httptest.NewRequest(http.MethodGet, "/api/rooms/ABCD/qr", nil)
	Handler(nil, "").ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub status = %d, want 503", recNil.Code)
	}

	recPost := httptest.NewRecorder()
	reqPost := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
	reqPost.SetPathValue("code", room.Code)
	h.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed || recPost.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST status=%d allow=%q", recPost.Code, recPost.Header().Get("Allow"))
	}

	recLongCode := httptest.NewRecorder()
	reqLongCode := httptest.NewRequest(http.MethodGet, "/api/rooms/long/qr", nil)
	reqLongCode.SetPathValue("code", strings.Repeat("A", maxQRRoomCodeLen+1))
	h.ServeHTTP(recLongCode, reqLongCode)
	if recLongCode.Code != http.StatusNotFound {
		t.Fatalf("oversized code status = %d, want 404", recLongCode.Code)
	}

	// publicBaseURL <= maxPublicBaseURLLen (512) whose resulting joinURL exceeds maxQRPayloadBytes (512) returns 400.
	longBase := "https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen-len("https://quiz.example.test/")-2)
	recTooLong := httptest.NewRecorder()
	reqTooLong := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqTooLong.SetPathValue("code", room.Code)
	Handler(hub, longBase).ServeHTTP(recTooLong, reqTooLong)
	if recTooLong.Code != http.StatusBadRequest {
		t.Fatalf("oversized payload status = %d, want 400", recTooLong.Code)
	}
	// publicBaseURL > maxPublicBaseURLLen is discarded by sanitizePublicBaseURL and falls back to request Host.
	overBase := "https://quiz.example.test/" + strings.Repeat("a", maxPublicBaseURLLen)
	if got := JoinURL(reqTLS, overBase, room.Code); !strings.HasPrefix(got, "https://quiz.example.test/sub/?room=") {
		t.Fatalf("over-limit publicBaseURL should be dropped, got %q", got)
	}
}

func TestQRHardenR265IfNoneMatchTagCapAndByteLimitLRUEviction(t *testing.T) {
	t.Parallel()

	target := `"0123456789abcdef0123456789abcdef"`
	if !ifNoneMatchMatches("*", target) {
		t.Fatal("wildcard * should match")
	}
	if !ifNoneMatchMatches(`"other", W/`+target, target) {
		t.Fatal("weak ETag should match")
	}
	// Exceeding maxIfNoneMatchTags (32): tag #33 must NOT match.
	var tags []string
	for range maxIfNoneMatchTags {
		tags = append(tags, `"deadbeefdeadbeefdeadbeefdeadbeef"`)
	}
	tags = append(tags, target)
	if ifNoneMatchMatches(strings.Join(tags, ","), target) {
		t.Fatal("tag beyond maxIfNoneMatchTags must not match")
	}
	// Exceeding maxIfNoneMatchLen (4096) must return false.
	if ifNoneMatchMatches(strings.Repeat("a", maxIfNoneMatchLen+1), target) {
		t.Fatal("oversized If-None-Match header must not match")
	}

	// Byte-limit LRU eviction, update accounting, empty/oversized ignore, and non-positive fallback defaults.
	c := newPNGLRUCacheWithByteLimit(10, 10)
	c.put("empty", nil)
	c.put("too-big", make([]byte, 11))
	if _, ok := c.get("empty"); ok {
		t.Fatal("empty entry must not be cached")
	}
	if _, ok := c.get("too-big"); ok {
		t.Fatal("oversized entry must not be cached")
	}

	c.put("a", []byte("123456")) // 6 bytes
	c.put("b", []byte("1234"))   // 10 bytes total
	// Access "a" so "b" becomes LRU.
	if _, ok := c.get("a"); !ok {
		t.Fatal("expected cache hit for a")
	}
	c.put("c", []byte("1234")) // evicts "b"
	if _, ok := c.get("b"); ok {
		t.Fatal("expected b evicted due to byte limit")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("expected a retained as MRU")
	}
	// Updating "c" to 6 bytes evicts "a" (6+6 > 10).
	c.put("c", []byte("123456"))
	if _, ok := c.get("a"); ok {
		t.Fatal("expected a evicted after c grew")
	}
	if got, ok := c.get("c"); !ok || len(got) != 6 {
		t.Fatalf("expected updated c len=6, got %d ok=%v", len(got), ok)
	}

	// Zero/negative limits fall back to defaults.
	def := newPNGLRUCacheWithByteLimit(0, -1)
	if def.maxSize != maxQRCacheEntries || def.maxBytes != maxQRCacheBytes {
		t.Fatalf("fallback cache limits = (%d, %d)", def.maxSize, def.maxBytes)
	}
}

func TestQRHardenR265CanceledContextMissAndConcurrentHandlerRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")

	// Canceled request context on cache miss returns cleanly with empty body (no PNG generated).
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	reqCanceled := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil).WithContext(cctx)
	reqCanceled.Host = "quiz.example.test"
	reqCanceled.SetPathValue("code", room.Code)
	recCanceled := httptest.NewRecorder()
	h.ServeHTTP(recCanceled, reqCanceled)
	if recCanceled.Body.Len() != 0 {
		t.Fatalf("expected empty body on canceled miss, got %d bytes", recCanceled.Body.Len())
	}

	// Populate cache and capture ETag.
	reqPrime := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
	reqPrime.Host = "quiz.example.test"
	reqPrime.SetPathValue("code", room.Code)
	recPrime := httptest.NewRecorder()
	h.ServeHTTP(recPrime, reqPrime)
	if recPrime.Code != http.StatusOK || recPrime.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("prime status=%d ct=%q", recPrime.Code, recPrime.Header().Get("Content-Type"))
	}
	etag := recPrime.Header().Get("ETag")
	if etag == "" || recPrime.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing ETag or nosniff header")
	}

	// Concurrent GET, HEAD, and 304 requests across distinct hosts under -race.
	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				method := http.MethodGet
				if i%3 == 0 {
					method = http.MethodHead
				}
				r := httptest.NewRequest(method, "https://quiz.example.test/api/rooms/"+room.Code+"/qr", nil)
				if i%4 == 0 {
					r.Host = "alt-" + string(rune('a'+(id%6))) + ".example.test"
				} else {
					r.Host = "quiz.example.test"
				}
				if i%5 == 0 {
					r.Header.Set("If-None-Match", "W/"+etag)
				}
				r.SetPathValue("code", room.Code)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != http.StatusOK && w.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", w.Code)
				}
				if method == http.MethodHead && w.Body.Len() != 0 {
					t.Errorf("HEAD returned %d bytes", w.Body.Len())
				}
			}
		}(g)
	}
	wg.Wait()
}
