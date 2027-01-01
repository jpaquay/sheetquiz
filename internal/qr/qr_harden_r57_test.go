package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR57SanitizeAndCacheConcurrency(t *testing.T) {
	if sanitizeHost("player.r57.local, 192.168.1.1") != "player.r57.local" {
		t.Errorf("unexpected sanitizeHost behavior")
	}
	if sanitizePrefix("/foo/../bar") != "" {
		t.Errorf("expected empty for traversal prefix")
	}
	if sanitizePublicBaseURL("https://player.r57.local/quiz?q=1") != "" {
		t.Errorf("expected empty for query base url")
	}

	cache := newPNGLRUCacheWithByteLimit(10, 1024)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key := "key-" + time.Now().String() + "-" + string(rune('A'+n%26))
			cache.put(key, []byte("dummy-token-r57-png-data"))
			_, _ = cache.get(key)
		}(i)
	}
	wg.Wait()
}

func TestQRHardenR57HandlerEdges(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, "https://player.r57.local"))

	req := httptest.NewRequest(http.MethodGet, "https://player.r57.local/api/rooms/"+room.Code+"/qr", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected status 200, got %d", rec.Code)
	}

	reqHead := httptest.NewRequest(http.MethodHead, "https://player.r57.local/api/rooms/"+room.Code+"/qr", nil)
	recHead := httptest.NewRecorder()
	mux.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK {
		t.Errorf("expected status 200 for HEAD, got %d", recHead.Code)
	}

	etag := rec.Header().Get("ETag")
	req304 := httptest.NewRequest(http.MethodGet, "https://player.r57.local/api/rooms/"+room.Code+"/qr", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	mux.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Errorf("expected status 304, got %d", rec304.Code)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reqCancel := httptest.NewRequest(http.MethodGet, "https://player.r57.local/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
	recCancel := httptest.NewRecorder()
	mux.ServeHTTP(recCancel, reqCancel)
}
