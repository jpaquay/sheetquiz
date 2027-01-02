package qr

import (
	"bytes"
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

func TestQRHardenR276JoinURLFallbackSchemeAndHostPrecedence(t *testing.T) {
	t.Run("nil request and invalid publicBaseURL fallbacks", func(t *testing.T) {
		if got := JoinURL(nil, "", "  ab12  "); got != "http://localhost/?room=AB12" {
			t.Fatalf("JoinURL(nil) = %q, want http://localhost/?room=AB12", got)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "quiz.example.invalid"
		req.RemoteAddr = "203.0.113.10:1234"
		for _, badBase := range []string{
			"ftp://quiz.example.invalid",
			"https://user:pass@quiz.example.invalid",
			"https://quiz.example.invalid?x=1",
			"https://quiz.example.invalid?",
			"https://quiz.example.invalid#frag",
			"https://a.invalid,b.invalid",
			"https://quiz.example.invalid/app/..",
			"https://quiz.example.invalid/app/./",
			"https://quiz.example.invalid/app%2e%2e",
			"https://quiz.example.invalid/app;v=1",
		} {
			if got := JoinURL(req, badBase, "r276"); got != "http://quiz.example.invalid/?room=R276" {
				t.Fatalf("bad publicBaseURL %q got %q, want fallback", badBase, got)
			}
		}
	})

	t.Run("trusted proxy invalid first proto hop TLS downgrade guard and IPv6 host", func(t *testing.T) {
		// Invalid first X-Forwarded-Proto hop ("ftp") falls through rather than reading second hop.
		rBadProto := httptest.NewRequest(http.MethodGet, "/", nil)
		rBadProto.Host = "[::1]:8080"
		rBadProto.RemoteAddr = "127.0.0.1:4444"
		rBadProto.Header.Set("X-Forwarded-Proto", "ftp, https")
		if got := JoinURL(rBadProto, "", "ab12"); got != "http://[::1]:8080/?room=AB12" {
			t.Fatalf("invalid first proto hop got %q", got)
		}

		// r.TLS != nil prevents X-Forwarded-Proto: http downgrade.
		rTLS := httptest.NewRequest(http.MethodGet, "/", nil)
		rTLS.TLS = &tls.ConnectionState{}
		rTLS.Host = "quiz.example.invalid"
		rTLS.RemoteAddr = "127.0.0.1:4444"
		rTLS.Header.Set("X-Forwarded-Proto", "http")
		if got := JoinURL(rTLS, "", "ab12"); got != "https://quiz.example.invalid/?room=AB12" {
			t.Fatalf("TLS downgrade guard failed: got %q", got)
		}

		// Empty r.Host + invalid X-Forwarded-Host falls back to localhost.
		rNoHost := httptest.NewRequest(http.MethodGet, "/", nil)
		rNoHost.Host = ""
		rNoHost.RemoteAddr = "127.0.0.1:4444"
		rNoHost.Header.Set("X-Forwarded-Host", "bad host/evil")
		if got := JoinURL(rNoHost, "", "ab12"); got != "http://localhost/?room=AB12" {
			t.Fatalf("empty host fallback got %q", got)
		}
	})

	t.Run("sanitizeHost exact length and port boundaries", func(t *testing.T) {
		host253 := strings.Repeat("a", 245) + ".invalid"
		if len(host253) != 253 {
			t.Fatalf("setup len=%d, want 253", len(host253))
		}
		if got := sanitizeHost(host253); got != host253 {
			t.Fatalf("253-byte host rejected: %q", got)
		}
		if got := sanitizeHost("a" + host253); got != "" {
			t.Fatalf("254-byte host accepted: %q", got)
		}
		if got := sanitizeHost("Quiz.Example.Invalid:65535"); got != "quiz.example.invalid:65535" {
			t.Fatalf("max valid port rejected: %q", got)
		}
		for _, bad := range []string{
			"quiz.example.invalid:0",
			"quiz.example.invalid:65536",
			"quiz.example.invalid:080",
			"quiz.example.invalid:",
			"[::1]:",
			"quiz;param.invalid",
		} {
			if got := sanitizeHost(bad); got != "" {
				t.Fatalf("sanitizeHost(%q) = %q, want empty", bad, got)
			}
		}
	})
}

func TestQRHardenR276HandlerHeadNotModifiedPayloadEscapeAndIfNoneMatch(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")

	// HEAD with If-None-Match: * returns 304 without Content-Type.
	head304Req := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	head304Req.SetPathValue("code", room.Code)
	head304Req.Host = "quiz.example.invalid"
	head304Req.Header.Set("If-None-Match", "*")
	head304Rec := httptest.NewRecorder()
	h.ServeHTTP(head304Rec, head304Req)
	if head304Rec.Code != http.StatusNotModified || head304Rec.Body.Len() != 0 || head304Rec.Header().Get("Content-Type") != "" {
		t.Fatalf("HEAD 304 got code=%d len=%d ct=%q", head304Rec.Code, head304Rec.Body.Len(), head304Rec.Header().Get("Content-Type"))
	}

	// HEAD with pre-canceled context still returns 200 image/png headers without encoding.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	headCanceled := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil).WithContext(canceledCtx)
	headCanceled.SetPathValue("code", room.Code)
	headCanceled.Host = "quiz.example.invalid"
	headCanceledRec := httptest.NewRecorder()
	h.ServeHTTP(headCanceledRec, headCanceled)
	if headCanceledRec.Code != http.StatusOK || headCanceledRec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD canceled got code=%d ct=%q", headCanceledRec.Code, headCanceledRec.Header().Get("Content-Type"))
	}

	// Invalid UTF-8 X-Forwarded-Prefix fails closed with 400 even when If-None-Match: * is present.
	badReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	badReq.SetPathValue("code", room.Code)
	badReq.Host = "quiz.example.invalid"
	badReq.RemoteAddr = "127.0.0.1:4000"
	badReq.Header.Set("X-Forwarded-Prefix", "/p/\xff")
	badReq.Header.Set("If-None-Match", "*")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 with wildcard ETag got %d, want 400", badRec.Code)
	}

	// Payload length > 512 bytes returns 400 via valid 507-byte publicBaseURL + room query.
	base := "https://" + strings.Repeat("h", 200) + ".invalid/" + strings.Repeat("p", 290)
	hLong := Handler(hub, base)
	longReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	longReq.SetPathValue("code", room.Code)
	longRec := httptest.NewRecorder()
	hLong.ServeHTTP(longRec, longReq)
	if longRec.Code != http.StatusBadRequest {
		t.Fatalf("oversized joinURL got %d, want 400", longRec.Code)
	}

	// ifNoneMatchMatches exact boundary matrix.
	const tag = `"0123456789abcdef0123456789abcdef"`
	if ifNoneMatchMatches("*", "") {
		t.Fatal("empty etag must never match wildcard")
	}
	if ifNoneMatchMatches("w/"+tag, tag) {
		t.Fatal("lowercase w/ weak prefix must not match")
	}
	if ifNoneMatchMatches(`"other", *`, tag) {
		t.Fatal("wildcard combined with another tag must not match")
	}
	overMax := tag + "," + strings.Repeat("a", maxIfNoneMatchLen)
	if ifNoneMatchMatches(overMax, tag) {
		t.Fatal("header exceeding maxIfNoneMatchLen must return false")
	}
	tags31 := strings.Repeat(`"x",`, maxIfNoneMatchTags-1)
	if !ifNoneMatchMatches(tags31+tag, tag) {
		t.Fatal("match at exact maxIfNoneMatchTags (32nd) should succeed")
	}
	tags32 := strings.Repeat(`"x",`, maxIfNoneMatchTags)
	if ifNoneMatchMatches(tags32+tag, tag) {
		t.Fatal("match beyond maxIfNoneMatchTags (33rd) must return false")
	}
}

func TestQRHardenR276LRUCacheDefaultsUpdateNoClobberAndEviction(t *testing.T) {
	def := newPNGLRUCacheWithByteLimit(0, -5)
	if def.maxSize != maxQRCacheEntries || def.maxBytes != maxQRCacheBytes {
		t.Fatalf("default limits got size=%d bytes=%d", def.maxSize, def.maxBytes)
	}

	c := newPNGLRUCacheWithByteLimit(4, 10)
	origA := []byte("123456") // 6 bytes
	origB := []byte("abcd")   // 4 bytes
	c.put("a", origA)
	c.put("b", origB)

	// Empty and oversized puts for existing key must not clobber or evict.
	c.put("a", nil)
	c.put("a", []byte("12345678901")) // 11 > maxBytes (10)
	gotA, ok := c.get("a")
	if !ok || !bytes.Equal(gotA, origA) {
		t.Fatalf("existing entry 'a' clobbered: ok=%v got=%q", ok, gotA)
	}
	if _, ok := c.get("b"); !ok {
		t.Fatal("existing entry 'b' should not have been evicted")
	}

	// Updating 'b' (now LRU tail after get('a')/get('b') order: 'b' MRU, 'a' LRU) to 7 bytes evicts 'a'.
	newB := []byte("1234567")
	c.put("b", newB)
	if _, ok := c.get("a"); ok {
		t.Fatal("expected LRU entry 'a' evicted after updating 'b' to 7 bytes")
	}
	gotB, ok := c.get("b")
	if !ok || !bytes.Equal(gotB, newB) {
		t.Fatalf("updated entry 'b' mismatch: ok=%v got=%q", ok, gotB)
	}
	if c.curBytes != len(newB) || len(c.entries) != 1 {
		t.Fatalf("byte/entry accounting drift: curBytes=%d entries=%d", c.curBytes, len(c.entries))
	}
}

func TestQRHardenR276ConcurrentHandlerHeadGet304AndCacheRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	sharedCache := newPNGLRUCacheWithByteLimit(8, 64)

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := range 25 {
				var req *http.Request
				switch (gid + i) % 4 {
				case 0:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.Host = "quiz.example.invalid"
				case 1:
					req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
					req.Host = "quiz.example.invalid"
				case 2:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.Host = "quiz.example.invalid"
					req.Header.Set("If-None-Match", "*")
				default:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.Host = "quiz.example.invalid"
					req.RemoteAddr = "127.0.0.1:4000"
					req.Header.Set("X-Forwarded-Prefix", "/bad/\xff")
				}
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				key := "k" + string(rune('a'+((gid+i)%6)))
				sharedCache.put(key, []byte("0123456789"))
				sharedCache.put(key, nil)
				sharedCache.put(key, bytes.Repeat([]byte("z"), 80))
				_, _ = sharedCache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
