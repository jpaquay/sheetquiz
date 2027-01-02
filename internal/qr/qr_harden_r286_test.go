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

func r286QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		Title:       "R286 QR Quiz",
		ScoringMode: "standard",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Prompt?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestQRHardenR286PinnedBaseOverridesMalformedProxyHeaders(t *testing.T) {
	hub := game.NewHubWithMaxRooms(time.Minute, 25*time.Millisecond, 4)
	defer hub.Close()

	room, err := hub.CreateRoom(r286QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Pinned publicBaseURL canonicalizes scheme+host and ignores spoofed/malformed X-Forwarded-* headers.
	pinned := "  HTTPS://Quiz.Example.Invalid:8443/Sub///  "
	h := Handler(hub, pinned)

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+strings.ToLower(room.Code)+"/qr", nil)
	req.SetPathValue("code", " "+strings.ToLower(room.Code)+" ")
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "spoof.example.invalid")
	req.Header.Set("X-Forwarded-Prefix", "/bad\xffprefix")

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
	wantURL := "https://quiz.example.invalid:8443/Sub/?room=" + room.Code
	if got := JoinURL(req, pinned, room.Code); got != wantURL {
		t.Fatalf("JoinURL = %q, want %q", got, wantURL)
	}
	if got, want := rec.Header().Get("ETag"), computeETag(wantURL); got != want {
		t.Fatalf("ETag = %q, want %q", got, want)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatal("response body is not a valid PNG")
	}
}

func TestQRHardenR286HandlerRoomCodeBoundsAndCanceledContextHitVsMiss(t *testing.T) {
	hub := game.NewHubWithMaxRooms(time.Minute, 25*time.Millisecond, 4)
	defer hub.Close()

	room, err := hub.CreateRoom(r286QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")

	// Exact maxQRRoomCodeLen (32) and over-limit (33) both fail with 404.
	for _, code := range []string{strings.Repeat("A", maxQRRoomCodeLen), strings.Repeat("A", maxQRRoomCodeLen+1)} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		req.SetPathValue("code", code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("code len=%d status=%d, want 404", len(code), rec.Code)
		}
	}

	// Invalid UTF-8 X-Forwarded-Prefix fails closed with 400 even when If-None-Match is "*".
	badReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	badReq.SetPathValue("code", room.Code)
	badReq.RemoteAddr = "127.0.0.1:22222"
	badReq.Host = "quiz.example.invalid"
	badReq.Header.Set("X-Forwarded-Prefix", "/p\xff")
	badReq.Header.Set("If-None-Match", "*")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid UTF-8 prefix with If-None-Match:* status=%d, want 400", badRec.Code)
	}

	// HEAD on cache miss returns 200 with Content-Type: image/png and empty body / no Content-Length.
	headReq := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	headReq.SetPathValue("code", room.Code)
	headReq.Host = "quiz.example.invalid"
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD miss status=%d, want 200", headRec.Code)
	}
	if ct := headRec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("HEAD Content-Type=%q, want image/png", ct)
	}
	if headRec.Body.Len() != 0 || headRec.Header().Get("Content-Length") != "" {
		t.Fatalf("HEAD miss should skip encoding: len=%d cl=%q", headRec.Body.Len(), headRec.Header().Get("Content-Length"))
	}
	etag := headRec.Header().Get("ETag")

	// HEAD with matching weak ETag returns 304 without Content-Type.
	head304 := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	head304.SetPathValue("code", room.Code)
	head304.Host = "quiz.example.invalid"
	head304.Header.Set("If-None-Match", "W/"+etag)
	head304Rec := httptest.NewRecorder()
	h.ServeHTTP(head304Rec, head304)
	if head304Rec.Code != http.StatusNotModified {
		t.Fatalf("HEAD 304 status=%d, want 304", head304Rec.Code)
	}
	if ct := head304Rec.Header().Get("Content-Type"); ct != "" {
		t.Fatalf("HEAD 304 Content-Type=%q, want empty", ct)
	}

	// Canceled context on cache MISS writes no PNG bytes.
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	missCanceled := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(cCtx)
	missCanceled.SetPathValue("code", room.Code)
	missCanceled.Host = "quiz.example.invalid"
	missCanceledRec := httptest.NewRecorder()
	h.ServeHTTP(missCanceledRec, missCanceled)
	if missCanceledRec.Body.Len() != 0 {
		t.Fatalf("canceled cache miss wrote %d bytes, want 0", missCanceledRec.Body.Len())
	}

	// Populate cache with a normal GET, then verify canceled context on cache HIT still serves PNG.
	warmReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	warmReq.SetPathValue("code", room.Code)
	warmReq.Host = "quiz.example.invalid"
	warmRec := httptest.NewRecorder()
	h.ServeHTTP(warmRec, warmReq)
	if warmRec.Code != http.StatusOK || warmRec.Body.Len() == 0 {
		t.Fatalf("warm GET failed: status=%d len=%d", warmRec.Code, warmRec.Body.Len())
	}

	hitCanceled := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(cCtx)
	hitCanceled.SetPathValue("code", room.Code)
	hitCanceled.Host = "quiz.example.invalid"
	hitCanceledRec := httptest.NewRecorder()
	h.ServeHTTP(hitCanceledRec, hitCanceled)
	if hitCanceledRec.Code != http.StatusOK || !bytes.Equal(hitCanceledRec.Body.Bytes(), warmRec.Body.Bytes()) {
		t.Fatalf("canceled cache hit mismatch: status=%d len=%d want=%d", hitCanceledRec.Code, hitCanceledRec.Body.Len(), warmRec.Body.Len())
	}
}

func TestQRHardenR286LRUCacheRefreshAndOverwriteByteAccounting(t *testing.T) {
	c := newPNGLRUCacheWithByteLimit(4, 10)
	c.put("a", []byte("1234")) // 4 bytes
	c.put("b", []byte("5678")) // 8 bytes

	// Touch "a" so "b" becomes LRU tail.
	if got, ok := c.get("a"); !ok || string(got) != "1234" {
		t.Fatalf("get(a) = (%q, %v)", got, ok)
	}

	// Insert "c" (4 bytes): total would be 12 > 10, so "b" must be evicted while hot "a" survives.
	c.put("c", []byte("9012"))
	if _, ok := c.get("b"); ok {
		t.Fatal("expected LRU entry b to be evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("expected refreshed entry a to remain cached")
	}
	if c.curBytes != 8 {
		t.Fatalf("curBytes = %d, want 8", c.curBytes)
	}

	// Overwriting "a" with an oversized payload (> maxBytes=10) must not clobber "a" or corrupt curBytes.
	c.put("a", []byte("12345678901"))
	if got, ok := c.get("a"); !ok || string(got) != "1234" {
		t.Fatalf("oversized overwrite clobbered a: (%q, %v)", got, ok)
	}
	if c.curBytes != 8 {
		t.Fatalf("curBytes after oversized overwrite = %d, want 8", c.curBytes)
	}

	// Overwriting "a" with a larger valid payload (7 bytes) evicts "c" (4 bytes) so curBytes == 7.
	c.put("a", []byte("abcdefg"))
	if c.curBytes != 7 || len(c.entries) != 1 {
		t.Fatalf("after grow overwrite: curBytes=%d entries=%d, want 7 and 1", c.curBytes, len(c.entries))
	}
	if _, ok := c.get("c"); ok {
		t.Fatal("expected c to be evicted after a grew")
	}

	// Overwriting "a" with empty payload is a no-op.
	c.put("a", nil)
	if got, ok := c.get("a"); !ok || string(got) != "abcdefg" || c.curBytes != 7 {
		t.Fatalf("empty overwrite mutated a: (%q, %v, curBytes=%d)", got, ok, c.curBytes)
	}
}

func TestQRHardenR286ConcurrentHandlerCacheAndJoinURLRace(t *testing.T) {
	hub := game.NewHubWithMaxRooms(time.Minute, 25*time.Millisecond, 4)
	defer hub.Close()

	room, err := hub.CreateRoom(r286QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(8, 32)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				method := http.MethodGet
				if j%3 == 0 {
					method = http.MethodHead
				}
				req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
				if j%5 == 0 {
					req = req.WithContext(canceledCtx)
				}
				req.SetPathValue("code", room.Code)
				req.RemoteAddr = "127.0.0.1:40000"
				if j%4 == 0 {
					req.Header.Set("X-Forwarded-Proto", "https, http")
					req.Header.Set("X-Forwarded-Host", fmt.Sprintf("H%d.Example.Invalid, bad", id%3))
					req.Header.Set("X-Forwarded-Prefix", "/sub/")
				} else if j%7 == 0 {
					req.Header.Set("X-Forwarded-Prefix", "/bad\xff")
				} else {
					req.Host = "quiz.example.invalid"
				}
				if j%2 == 0 {
					req.Header.Set("If-None-Match", "*")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				_ = JoinURL(req, "", room.Code)

				key := fmt.Sprintf("k-%d", j%6)
				cache.put(key, bytes.Repeat([]byte("z"), (j%12)+1))
				_, _ = cache.get(key)
			}
		}(i)
	}
	wg.Wait()
}
