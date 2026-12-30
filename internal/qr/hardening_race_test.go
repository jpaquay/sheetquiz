package qr

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestSanitizePrefixEncodedTraversalAndControls(t *testing.T) {
	badPrefixes := []string{
		"",
		"quiz",
		"//evil.com",
		"/quiz/../admin",
		"/quiz/%2e%2e/admin",
		"/quiz/%2E%2E/admin",
		"/%2f/evil.com",
		"/%2F/evil.com",
		"/quiz/%5cadmin",
		"/quiz/%5Cadmin",
		"/quiz/%00",
		"/quiz/%0a",
		"/quiz/%0D",
		"/quiz/%252e%252e/admin",
		"/quiz/./admin",
		"/quiz/.",
		"/quiz\r\nX-Injected: 1",
		"/quiz?a=b",
		"/quiz#frag",
		"/quiz;jsessionid=1",
		"/" + strings.Repeat("a", 129),
	}
	for _, bad := range badPrefixes {
		if got := sanitizePrefix(bad); got != "" {
			t.Fatalf("sanitizePrefix(%q) = %q, want empty", bad, got)
		}
	}
	if got := sanitizePrefix("/app/quiz/"); got != "/app/quiz" {
		t.Fatalf("sanitizePrefix(/app/quiz/) = %q, want /app/quiz", got)
	}
}

func TestHandlerConcurrentLRUEvictionAndConditionalRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			// Exceed maxQRCacheEntries across goroutines to exercise LRU eviction and hits concurrently.
			for i := 0; i < 32; i++ {
				host := fmt.Sprintf("quiz-%d-%d.example.com", id, i%24)
				prefix := fmt.Sprintf("/p%d", i%3)
				req := httptest.NewRequest(http.MethodGet, "https://"+host+"/api/rooms/"+room.Code+"/qr", nil)
				req.RemoteAddr = "127.0.0.1:8080"
				req.Host = host
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("X-Forwarded-Prefix", prefix)
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					errCh <- fmt.Errorf("GET status=%d for %s%s", rec.Code, host, prefix)
					return
				}
				if !bytes.HasPrefix(rec.Body.Bytes(), pngMagic) {
					errCh <- fmt.Errorf("missing PNG magic for %s%s", host, prefix)
					return
				}
				etag := rec.Header().Get("ETag")
				if etag == "" {
					errCh <- fmt.Errorf("missing ETag for %s%s", host, prefix)
					return
				}

				// Conditional GET with matching ETag returns 304 and empty body.
				condReq := httptest.NewRequest(http.MethodGet, "https://"+host+"/api/rooms/"+room.Code+"/qr", nil)
				condReq.RemoteAddr = "127.0.0.1:8080"
				condReq.Host = host
				condReq.Header.Set("X-Forwarded-Proto", "https")
				condReq.Header.Set("X-Forwarded-Prefix", prefix)
				condReq.Header.Set("If-None-Match", "W/"+etag)
				condReq.SetPathValue("code", room.Code)
				condRec := httptest.NewRecorder()
				h.ServeHTTP(condRec, condReq)
				if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
					errCh <- fmt.Errorf("304 mismatch: code=%d len=%d", condRec.Code, condRec.Body.Len())
					return
				}

				// HEAD returns 200 with empty body.
				headReq := httptest.NewRequest(http.MethodHead, "https://"+host+"/api/rooms/"+room.Code+"/qr", nil)
				headReq.RemoteAddr = "127.0.0.1:8080"
				headReq.Host = host
				headReq.Header.Set("X-Forwarded-Proto", "https")
				headReq.Header.Set("X-Forwarded-Prefix", prefix)
				headReq.SetPathValue("code", room.Code)
				headRec := httptest.NewRecorder()
				h.ServeHTTP(headRec, headReq)
				if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
					errCh <- fmt.Errorf("HEAD mismatch: code=%d len=%d", headRec.Code, headRec.Body.Len())
					return
				}

				// Oversized room code returns 404.
				badReq := httptest.NewRequest(http.MethodGet, "https://"+host+"/api/rooms/x/qr", nil)
				badReq.SetPathValue("code", strings.Repeat("Z", maxQRRoomCodeLen+1))
				badRec := httptest.NewRecorder()
				h.ServeHTTP(badRec, badReq)
				if badRec.Code != http.StatusNotFound {
					errCh <- fmt.Errorf("oversized code status=%d, want 404", badRec.Code)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func TestQRBoundsNilHubByteBudgetAndIfNoneMatchRace(t *testing.T) {
	// 1. Nil hub returns 503 instead of panicking.
	nilRec := httptest.NewRecorder()
	Handler(nil, "https://quiz.example.com").ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/api/rooms/ABC123/qr", nil))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil hub status = %d, want 503", nilRec.Code)
	}

	// 2. sanitizePublicBaseURL rejects traversal, encoded CRLF, and double encoding.
	for _, bad := range []string{
		"https://quiz.example.com/a/../b",
		"https://quiz.example.com/a/%2e%2e/b",
		"https://quiz.example.com/a/%0d%0ab",
		"https://quiz.example.com/a/%252eb",
		"https://quiz.example.com:notaport",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}

	// 3. ifNoneMatchMatches rejects empty etag, oversized headers, and caps tag count.
	etag := `"abc123"`
	if ifNoneMatchMatches(`"abc123"`, "") {
		t.Fatal("empty etag must never match")
	}
	if ifNoneMatchMatches(`"`+strings.Repeat("a", maxIfNoneMatchLen)+`"`, etag) {
		t.Fatal("oversized If-None-Match header must not match")
	}
	manyTags := strings.Repeat(`"x",`, maxIfNoneMatchTags) + etag
	if ifNoneMatchMatches(manyTags, etag) {
		t.Fatal("If-None-Match tag past maxIfNoneMatchTags must not be scanned")
	}
	exactLimit := strings.Repeat(`"x",`, maxIfNoneMatchTags-1) + etag
	if !ifNoneMatchMatches(exactLimit, etag) {
		t.Fatal("If-None-Match tag at maxIfNoneMatchTags boundary should match")
	}

	// 4. pngLRUCache byte-budget eviction and Content-Length consistency under -race.
	bc := newPNGLRUCacheWithByteLimit(16, 10)
	bc.put("too-big", make([]byte, 11))
	if _, ok := bc.get("too-big"); ok {
		t.Fatal("entry exceeding byte limit must not be cached")
	}
	bc.put("empty", nil)
	if _, ok := bc.get("empty"); ok {
		t.Fatal("empty entry must not be cached")
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				k := fmt.Sprintf("k-%d-%d", id, i%5)
				bc.put(k, []byte{1, 2, 3, 4})
				_, _ = bc.get(k)
			}
		}(g)
	}
	wg.Wait()
	bc.mu.Lock()
	if bc.curBytes > bc.maxBytes || len(bc.entries) > bc.maxSize {
		t.Fatalf("cache budget violated: curBytes=%d maxBytes=%d entries=%d maxSize=%d", bc.curBytes, bc.maxBytes, len(bc.entries), bc.maxSize)
	}
	bc.mu.Unlock()

	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.com")
	req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET qr status = %d, want 200", rec.Code)
	}
	if wantCL := strconv.Itoa(rec.Body.Len()); rec.Header().Get("Content-Length") != wantCL {
		t.Fatalf("Content-Length = %q, want %q", rec.Header().Get("Content-Length"), wantCL)
	}
}
