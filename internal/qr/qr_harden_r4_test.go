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

func TestQRHardenR4HandlerMethodNotAllowedAndNilHub(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://quiz.example.test")
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		t.Run("method_"+method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("%s status = %d, want 405", method, rec.Code)
			}
			if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
				t.Fatalf("%s Allow = %q, want %q", method, allow, "GET, HEAD")
			}
		})
	}

	nilHandler := Handler(nil, "")
	for _, tc := range []struct {
		method string
		want   int
	}{
		{http.MethodGet, http.StatusServiceUnavailable},
		{http.MethodHead, http.StatusServiceUnavailable},
		{http.MethodPost, http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(tc.method, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		nilHandler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("nil hub %s status = %d, want %d", tc.method, rec.Code, tc.want)
		}
	}
}

func TestQRHardenR4SanitizePublicBaseURLDotSegmentsAndMalformed(t *testing.T) {
	badURLs := []string{
		"",
		"   ",
		"https://quiz.example.test/./app",
		"https://quiz.example.test/app/.",
		"https://quiz.example.test/app/./sub",
		"https://quiz.example.test/app/../sub",
		`https://quiz.example.test/app\sub`,
		"https://quiz.example.test/app/%2e/sub",
		"https://quiz.example.test/app/%2fsub",
		"https://quiz.example.test/app/%5csub",
		"https://quiz.example.test/app/%00sub",
		"https://quiz.example.test/app/%0asub",
		"https://quiz.example.test/app/%0dsub",
		"https://quiz.example.test/app/%252e",
		"https://user:pass@quiz.example.test/app",
		"https://quiz.example.test/app?x=1",
		"https://quiz.example.test/app#frag",
		"ftp://quiz.example.test/app",
		"https://quiz.example.test/\x7fbad",
		"https://quiz.example.test/" + strings.Repeat("x", maxPublicBaseURLLen),
	}
	for _, raw := range badURLs {
		if got := sanitizePublicBaseURL(raw); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", raw, got)
		}
	}

	if got := sanitizePublicBaseURL("https://quiz.example.test/app///"); got != "https://quiz.example.test/app" {
		t.Fatalf("sanitizePublicBaseURL valid = %q", got)
	}

	// Nil request safety in JoinURL.
	if got := JoinURL(nil, "", " abc234 "); got != "http://localhost/?room=ABC234" {
		t.Fatalf("JoinURL(nil, empty) = %q, want http://localhost/?room=ABC234", got)
	}
	if got := JoinURL(nil, "https://quiz.example.test/app/", "abc234"); got != "https://quiz.example.test/app/?room=ABC234" {
		t.Fatalf("JoinURL(nil, base) = %q, want https://quiz.example.test/app/?room=ABC234", got)
	}
}

func TestQRHardenR4HandlerCancelledContextSkipsEncode(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://quiz.example.test")

	// Pre-cancelled context on cache miss returns without writing a PNG body.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reqCancel := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
	reqCancel.SetPathValue("code", room.Code)
	recCancel := httptest.NewRecorder()
	h.ServeHTTP(recCancel, reqCancel)
	if recCancel.Body.Len() != 0 {
		t.Fatalf("cancelled request wrote %d bytes, want 0", recCancel.Body.Len())
	}

	// Subsequent live request encodes and serves valid PNG with security/caching headers.
	reqOK := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqOK.SetPathValue("code", room.Code)
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("GET qr status = %d, want 200", recOK.Code)
	}
	pngMagic := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	if !bytes.HasPrefix(recOK.Body.Bytes(), pngMagic) {
		t.Fatal("response body does not start with PNG signature")
	}
	if recOK.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header: %q", recOK.Header().Get("X-Content-Type-Options"))
	}
	etag := recOK.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header")
	}

	// Conditional 304 and HEAD 200.
	req304 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req304.SetPathValue("code", room.Code)
	req304.Header.Set("If-None-Match", "W/"+etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("304 response = (%d, %d bytes), want (304, 0 bytes)", rec304.Code, rec304.Body.Len())
	}

	reqHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	reqHead.SetPathValue("code", room.Code)
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD response = (%d, %d bytes, %q)", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Type"))
	}
}

func TestQRHardenR4ConcurrentCacheAndHandlerRace(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(8, 256)
	seedReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	etag := computeETag(JoinURL(seedReq, "", room.Code))

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				key := fmt.Sprintf("k-%d", (id+i)%12)
				cache.put(key, bytes.Repeat([]byte("p"), 16+(i%32)))
				_, _ = cache.get(key)

				var req *http.Request
				switch (id + i) % 5 {
				case 0:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
				case 1:
					req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
				case 2:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
					req.Header.Set("If-None-Match", etag)
				case 3:
					req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
				case 4:
					req = httptest.NewRequest(http.MethodGet, "/api/rooms/BAD!!/qr", nil)
					req.SetPathValue("code", "BAD!!")
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)

				want := http.StatusOK
				switch (id + i) % 5 {
				case 2:
					want = http.StatusNotModified
				case 3:
					want = http.StatusMethodNotAllowed
				case 4:
					want = http.StatusNotFound
				}
				if rec.Code != want {
					errCh <- fmt.Errorf("g=%d i=%d mode=%d: status=%d want=%d", id, i, (id+i)%5, rec.Code, want)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	cache.mu.Lock()
	curBytes := cache.curBytes
	curLen := len(cache.entries)
	cache.mu.Unlock()
	if curBytes > cache.maxBytes || curLen > cache.maxSize {
		t.Fatalf("cache invariants violated: len=%d (max %d) bytes=%d (max %d)", curLen, cache.maxSize, curBytes, cache.maxBytes)
	}
}
