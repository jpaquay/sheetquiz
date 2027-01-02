package qr

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR275SanitizePrefixBoundariesAndInvalidUTF8FailClosed(t *testing.T) {
	t.Run("sanitizePrefix exact length traversal encoding and control rune matrix", func(t *testing.T) {
		exact128 := "/" + strings.Repeat("a", 127)
		if got := sanitizePrefix(exact128); got != exact128 {
			t.Fatalf("len 128 prefix got %q, want %q", got, exact128)
		}
		if got := sanitizePrefix(exact128 + "b"); got != "" {
			t.Fatalf("len 129 prefix must be rejected, got %q", got)
		}
		if got := sanitizePrefix(" /quiz/app/ , /ignored "); got != "/quiz/app" {
			t.Fatalf("comma/trailing slash prefix got %q, want /quiz/app", got)
		}
		for _, bad := range []string{
			"",
			"/",
			"//evil.example.invalid",
			"/app/../secret",
			"/app/./here",
			"/app/.",
			"/app/%2e%2e",
			"/app/%2fadmin",
			"/app/%5cwin",
			"/app/%00",
			"/app/%0a",
			"/app/%0d",
			"/app/%252e",
			"/app;jsessionid=1",
			"/app?x=1",
			"/app#frag",
			"/app\\back",
			"/app@host",
			"/app\u200bname",
			"/app\u2028line",
			"/app\u2029para",
		} {
			if got := sanitizePrefix(bad); got != "" {
				t.Fatalf("sanitizePrefix(%q) = %q, want empty", bad, got)
			}
		}
	})

	t.Run("invalid UTF-8 prefix passes through JoinURL so Handler fails closed with 400", func(t *testing.T) {
		hub := game.NewHub(10*time.Minute, time.Minute)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		badPrefix := "/app/\xff"
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		req.Host = "quiz.example.invalid"
		req.RemoteAddr = "127.0.0.1:4000"
		req.Header.Set("X-Forwarded-Prefix", badPrefix)

		joinURL := JoinURL(req, "", room.Code)
		if utf8.ValidString(joinURL) {
			t.Fatalf("expected invalid UTF-8 preserved in joinURL for fail-closed check, got %q", joinURL)
		}

		rec := httptest.NewRecorder()
		Handler(hub, "").ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid UTF-8 X-Forwarded-Prefix got %d, want 400", rec.Code)
		}
	})

	t.Run("sanitizeHost and sanitizePublicBaseURL reject invalid UTF-8 and Cf/Zl/Zp runes", func(t *testing.T) {
		for _, bad := range []string{"quiz.\xff.invalid", "quiz\u200b.invalid", "quiz\u2028.invalid", "quiz\u2029.invalid"} {
			if got := sanitizeHost(bad); got != "" {
				t.Fatalf("sanitizeHost(%q) = %q, want empty", bad, got)
			}
			if got := sanitizePublicBaseURL("https://" + bad); got != "" {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
			}
		}
	})

	t.Run("JoinURL honors RemoteAddr empty vs untrusted and TLS over X-Forwarded-Proto", func(t *testing.T) {
		// Untrusted TEST-NET peer ignores all forwarded headers.
		rUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
		rUntrusted.Host = "quiz.example.invalid"
		rUntrusted.RemoteAddr = "203.0.113.10:8080"
		rUntrusted.Header.Set("X-Forwarded-Proto", "https")
		rUntrusted.Header.Set("X-Forwarded-Host", "evil.example.invalid")
		rUntrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
		if got := JoinURL(rUntrusted, "", " ab12 "); got != "http://quiz.example.invalid/?room=AB12" {
			t.Fatalf("untrusted JoinURL got %q", got)
		}

		// Empty RemoteAddr trusts proxy headers.
		rEmpty := httptest.NewRequest(http.MethodGet, "/", nil)
		rEmpty.Host = "internal.invalid"
		rEmpty.RemoteAddr = ""
		rEmpty.Header.Set("X-Forwarded-Proto", "https, http")
		rEmpty.Header.Set("X-Forwarded-Host", "Quiz.Example.Invalid, other.invalid")
		rEmpty.Header.Set("X-Forwarded-Prefix", "/sub/")
		if got := JoinURL(rEmpty, "", "ab12"); got != "https://quiz.example.invalid/sub/?room=AB12" {
			t.Fatalf("empty RemoteAddr JoinURL got %q", got)
		}
	})
}

func TestQRHardenR275HandlerNilHubMethodsHeadersAndPayloadLimit(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Nil hub returns 503.
	recNil := httptest.NewRecorder()
	reqNil := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqNil.SetPathValue("code", room.Code)
	Handler(nil, "").ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub got %d, want 503", recNil.Code)
	}

	h := Handler(hub, "HTTPS://Quiz.Example.Invalid")

	// Disallowed method returns 405 with Allow header.
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(m, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s got %d Allow=%q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}

	// Empty or >32 char room code returns 404.
	for _, code := range []string{"", strings.Repeat("A", maxQRRoomCodeLen+1), "ZZZZ"} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		req.SetPathValue("code", code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("room code len=%d got %d, want 404", len(code), rec.Code)
		}
	}

	// HEAD returns PNG headers and empty body; GET returns valid PNG magic bytes.
	headReq := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	headReq.SetPathValue("code", room.Code)
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD got %d len=%d", headRec.Code, headRec.Body.Len())
	}
	etag := headRec.Header().Get("ETag")
	if etag == "" || headRec.Header().Get("X-Content-Type-Options") != "nosniff" || headRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("unexpected HEAD headers: %#v", headRec.Header())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	getReq.SetPathValue("code", room.Code)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	pngMagic := []byte("\x89PNG\r\n\x1a\n")
	if getRec.Code != http.StatusOK || !bytes.HasPrefix(getRec.Body.Bytes(), pngMagic) {
		t.Fatalf("GET invalid PNG response code=%d len=%d", getRec.Code, getRec.Body.Len())
	}

	// Canceled context on cache hit still serves cached PNG.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	hitReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(canceledCtx)
	hitReq.SetPathValue("code", room.Code)
	hitRec := httptest.NewRecorder()
	h.ServeHTTP(hitRec, hitReq)
	if hitRec.Code != http.StatusOK || !bytes.HasPrefix(hitRec.Body.Bytes(), pngMagic) {
		t.Fatalf("cache hit with canceled ctx failed: code=%d len=%d", hitRec.Code, hitRec.Body.Len())
	}

	// If-None-Match exact tag and weak tag return 304.
	inmReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	inmReq.SetPathValue("code", room.Code)
	inmReq.Header.Set("If-None-Match", "W/"+etag)
	inmRec := httptest.NewRecorder()
	h.ServeHTTP(inmRec, inmReq)
	if inmRec.Code != http.StatusNotModified || inmRec.Body.Len() != 0 {
		t.Fatalf("304 mismatch: code=%d len=%d", inmRec.Code, inmRec.Body.Len())
	}

	// Exact maxQRPayloadBytes (512) succeeds; 513 returns 400.
	suffixLen := len("/?room=" + room.Code)
	baseLen := maxQRPayloadBytes - suffixLen
	basePrefix := "https://quiz.example.invalid/"
	exactBase := basePrefix + strings.Repeat("a", baseLen-len(basePrefix))
	reqExact := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqExact.SetPathValue("code", room.Code)
	recExact := httptest.NewRecorder()
	Handler(hub, exactBase).ServeHTTP(recExact, reqExact)
	if recExact.Code != http.StatusOK {
		t.Fatalf("exact 512 payload got %d, want 200", recExact.Code)
	}

	overBase := exactBase + "b"
	reqOver := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqOver.SetPathValue("code", room.Code)
	recOver := httptest.NewRecorder()
	Handler(hub, overBase).ServeHTTP(recOver, reqOver)
	if recOver.Code != http.StatusBadRequest {
		t.Fatalf("513 payload got %d, want 400", recOver.Code)
	}
}

func TestQRHardenR275LRUCacheByteAccountingAndOversizedEntries(t *testing.T) {
	defCache := newPNGLRUCacheWithByteLimit(0, 0)
	if defCache.maxSize != maxQRCacheEntries || defCache.maxBytes != maxQRCacheBytes {
		t.Fatalf("default limits mismatch: size=%d bytes=%d", defCache.maxSize, defCache.maxBytes)
	}

	c := newPNGLRUCacheWithByteLimit(4, 10)
	c.put("k1", []byte("1234"))
	c.put("k2", []byte("5678"))
	if c.curBytes != 8 {
		t.Fatalf("curBytes=%d, want 8", c.curBytes)
	}

	// Empty and oversized entries must be ignored without evicting k1/k2.
	c.put("empty", nil)
	c.put("huge", make([]byte, 11))
	if c.curBytes != 8 || len(c.entries) != 2 {
		t.Fatalf("ignored puts mutated cache: curBytes=%d len=%d", c.curBytes, len(c.entries))
	}

	// Promote k1 to MRU; updating k2 to 7 bytes forces eviction of k2? No, k1 stays only if k2 evicted or k1 evicted to fit.
	if _, ok := c.get("k1"); !ok {
		t.Fatal("expected k1 hit")
	}
	c.put("k2", []byte("abcdefg")) // 7 bytes; total would be 11 -> evict LRU (k1) to leave k2 (7 bytes).
	if c.curBytes > c.maxBytes || c.curBytes != 7 {
		t.Fatalf("after update curBytes=%d, want 7 (max %d)", c.curBytes, c.maxBytes)
	}
	if _, ok := c.get("k2"); !ok {
		t.Fatal("expected updated k2 retained")
	}
}

func TestQRHardenR275ConcurrentJoinURLCacheAndHandlerRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(8, 64)

	var wg sync.WaitGroup
	for w := range 10 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
				req.SetPathValue("code", room.Code)
				req.Host = "quiz.example.invalid"
				switch (id + i) % 4 {
				case 0:
					req.RemoteAddr = "127.0.0.1:4000"
					req.Header.Set("X-Forwarded-Proto", "https")
					req.Header.Set("X-Forwarded-Prefix", "/p")
				case 1:
					req.Method = http.MethodHead
					req.RemoteAddr = "127.0.0.1:4000"
				case 2:
					req.RemoteAddr = "203.0.113.99:5000"
					req.Header.Set("X-Forwarded-Host", "spoof.example.invalid")
				case 3:
					req.RemoteAddr = "127.0.0.1:4000"
					req.Header.Set("X-Forwarded-Prefix", "/bad/\xff")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				_ = JoinURL(req, "", room.Code)

				key := "k-" + string(rune('a'+(id+i)%10))
				cache.put(key, bytes.Repeat([]byte{byte(i)}, 16))
				_, _ = cache.get(key)
			}
		}(w)
	}
	wg.Wait()
}
