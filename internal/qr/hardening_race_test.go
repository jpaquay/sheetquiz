package qr

import (
	"bytes"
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
