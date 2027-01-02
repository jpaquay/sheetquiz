package qr

import (
	"bytes"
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

func TestQRHardenR279JoinURLUntrustedProxyAndBaseCanonicalization(t *testing.T) {
	t.Run("untrusted peer cannot spoof forwarded headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "quiz.example.invalid"
		req.RemoteAddr = "203.0.113.50:9999"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "evil.example.invalid")
		req.Header.Set("X-Forwarded-Prefix", "/spoof")

		got := JoinURL(req, "", " r279 ")
		want := "http://quiz.example.invalid/?room=R279"
		if got != want {
			t.Fatalf("untrusted peer JoinURL = %q, want %q", got, want)
		}
	})

	t.Run("trusted proxy first hop precedence and prefix trailing slash trimming", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "internal.example.invalid"
		req.RemoteAddr = "127.0.0.1:4321"
		req.Header.Set("X-Forwarded-Proto", "HTTPS, http")
		req.Header.Set("X-Forwarded-Host", "Play.Example.Invalid, other.invalid")
		req.Header.Set("X-Forwarded-Prefix", "/quiz-app///, /ignored")

		got := JoinURL(req, "", "ab12")
		want := "https://play.example.invalid/quiz-app/?room=AB12"
		if got != want {
			t.Fatalf("trusted proxy JoinURL = %q, want %q", got, want)
		}

		// Invalid first hop must not fall through to second hop.
		reqBad := httptest.NewRequest(http.MethodGet, "/", nil)
		reqBad.Host = "internal.example.invalid"
		reqBad.RemoteAddr = "127.0.0.1:4321"
		reqBad.Header.Set("X-Forwarded-Proto", "ws, https")
		if got := JoinURL(reqBad, "", "ab12"); got != "http://internal.example.invalid/?room=AB12" {
			t.Fatalf("invalid first proto hop got %q", got)
		}
	})

	t.Run("publicBaseURL canonicalizes scheme host and rejects encoded traversal", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = "fallback.example.invalid"
		req.RemoteAddr = "203.0.113.10:1111"

		gotUpper := JoinURL(req, "  HTTPS://Quiz.Example.INVALID:8443/QuizApp/  ", "ab12")
		gotLower := JoinURL(req, "https://quiz.example.invalid:8443/QuizApp", "AB12")
		if gotUpper != gotLower {
			t.Fatalf("canonicalization mismatch: %q vs %q", gotUpper, gotLower)
		}
		if computeETag(gotUpper) != computeETag(gotLower) {
			t.Fatal("expected identical ETag for canonicalized equivalent base URLs")
		}

		for _, bad := range []string{
			"https://quiz.example.invalid/a/%2E%2E/b",
			"https://quiz.example.invalid/a%2Fb",
			"https://quiz.example.invalid/a%5Cb",
			"https://quiz.example.invalid/a%252e%252e",
			"https://quiz.example.invalid/a%00b",
			"https://quiz.example.invalid/a%0Ab",
			"https://quiz.example.invalid/a%0Db",
		} {
			if got := JoinURL(req, bad, "ab12"); got != "http://fallback.example.invalid/?room=AB12" {
				t.Fatalf("bad encoded publicBaseURL %q accepted as %q", bad, got)
			}
		}
	})
}

func TestQRHardenR279IfNoneMatchWeakTagsLimitsAndHandlerGuards(t *testing.T) {
	t.Run("ifNoneMatchMatches RFC weak prefix whitespace and tag count bounds", func(t *testing.T) {
		etag := computeETag("https://quiz.example.invalid/?room=R279")

		if !ifNoneMatchMatches("W/"+etag, etag) {
			t.Fatal("expected weak W/ tag match")
		}
		if ifNoneMatchMatches("w/"+etag, etag) {
			t.Fatal("lowercase w/ prefix must not match per RFC 9110")
		}
		if !ifNoneMatchMatches(`"other-1",   W/`+etag+`  , "other-2"`, etag) {
			t.Fatal("expected match inside whitespace-padded list")
		}

		// Exactly maxIfNoneMatchTags (32) tags with match at slot #32 succeeds.
		tags32 := make([]string, maxIfNoneMatchTags)
		for i := range maxIfNoneMatchTags - 1 {
			tags32[i] = fmt.Sprintf(`"t-%d"`, i)
		}
		tags32[maxIfNoneMatchTags-1] = etag
		if !ifNoneMatchMatches(strings.Join(tags32, ","), etag) {
			t.Fatal("expected match at maxIfNoneMatchTags boundary")
		}

		// Match at slot #33 is beyond cap and must not match.
		tags33 := append(append([]string{}, tags32[:maxIfNoneMatchTags-1]...), `"extra"`, etag)
		if ifNoneMatchMatches(strings.Join(tags33, ","), etag) {
			t.Fatal("tag beyond maxIfNoneMatchTags must not match")
		}

		// Over-length header rejected.
		if ifNoneMatchMatches(strings.Repeat("a", maxIfNoneMatchLen+1), etag) {
			t.Fatal("oversized If-None-Match header must not match")
		}
	})

	t.Run("Handler rejects disallowed methods long code and handles canceled miss vs hit", func(t *testing.T) {
		hub := game.NewHub(10*time.Minute, time.Minute)
		defer hub.Close()
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		h := Handler(hub, "HTTPS://Quiz.Example.INVALID/App/")

		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions} {
			req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("method %s got %d, want 405", method, rec.Code)
			}
			if rec.Header().Get("Allow") != "GET, HEAD" {
				t.Fatalf("method %s Allow = %q, want GET, HEAD", method, rec.Header().Get("Allow"))
			}
		}

		// Room code longer than maxQRRoomCodeLen returns 404.
		longCode := strings.Repeat("A", maxQRRoomCodeLen+1)
		reqLong := httptest.NewRequest(http.MethodGet, "/api/rooms/"+longCode+"/qr", nil)
		reqLong.SetPathValue("code", longCode)
		recLong := httptest.NewRecorder()
		h.ServeHTTP(recLong, reqLong)
		if recLong.Code != http.StatusNotFound {
			t.Fatalf("long code got %d, want 404", recLong.Code)
		}

		// Canceled context on cache miss returns empty body without encoding PNG.
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		reqMiss := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(canceledCtx)
		reqMiss.SetPathValue("code", room.Code)
		recMiss := httptest.NewRecorder()
		h.ServeHTTP(recMiss, reqMiss)
		if recMiss.Body.Len() != 0 {
			t.Fatalf("expected empty body on pre-canceled cache miss, got %d bytes", recMiss.Body.Len())
		}

		// Warm the cache via normal GET.
		reqWarm := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		reqWarm.SetPathValue("code", room.Code)
		recWarm := httptest.NewRecorder()
		h.ServeHTTP(recWarm, reqWarm)
		if recWarm.Code != http.StatusOK || recWarm.Body.Len() == 0 {
			t.Fatalf("warm GET failed: status=%d len=%d", recWarm.Code, recWarm.Body.Len())
		}
		if recWarm.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing nosniff header")
		}
		etag := recWarm.Header().Get("ETag")

		// Equivalent lowercase base URL handler produces matching ETag and returns 304 for weak tag.
		req304 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		req304.SetPathValue("code", room.Code)
		req304.Header.Set("If-None-Match", "W/"+etag)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Fatalf("weak ETag 304 failed: status=%d len=%d", rec304.Code, rec304.Body.Len())
		}

		// Cache hit still responds with valid PNG even after context is canceled.
		reqHit := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(canceledCtx)
		reqHit.SetPathValue("code", room.Code)
		recHit := httptest.NewRecorder()
		h.ServeHTTP(recHit, reqHit)
		if recHit.Code != http.StatusOK || !bytes.Equal(recHit.Body.Bytes(), recWarm.Body.Bytes()) {
			t.Fatalf("cache hit mismatch: status=%d", recHit.Code)
		}
	})
}

func TestQRHardenR279ConcurrentCacheByteAccountingAndHandlerRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.invalid/r279")

	cache := newPNGLRUCacheWithByteLimit(8, 64)
	var wg sync.WaitGroup

	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 40 {
				key := fmt.Sprintf("k-%d", (id+i)%10)
				switch i % 4 {
				case 0:
					cache.put(key, bytes.Repeat([]byte("a"), 16))
				case 1:
					// Oversized and empty puts must be ignored without corrupting cache.
					cache.put(key, nil)
					cache.put(key, bytes.Repeat([]byte("z"), 65))
				case 2:
					_, _ = cache.get(key)
				case 3:
					cache.put(key, bytes.Repeat([]byte("b"), 24))
				}

				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
				req.SetPathValue("code", room.Code)
				if i%3 == 0 {
					req.Method = http.MethodHead
				}
				if i%5 == 0 {
					req.Header.Set("If-None-Match", "*")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
					t.Errorf("unexpected status %d", rec.Code)
				}
				_ = JoinURL(req, "HTTPS://Quiz.Example.INVALID/r279/", room.Code)
			}
		}(g)
	}
	wg.Wait()

	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.curBytes < 0 || cache.curBytes > cache.maxBytes {
		t.Fatalf("cache curBytes out of bounds: %d (max %d)", cache.curBytes, cache.maxBytes)
	}
	if len(cache.entries) > cache.maxSize {
		t.Fatalf("cache entries out of bounds: %d (max %d)", len(cache.entries), cache.maxSize)
	}
}
