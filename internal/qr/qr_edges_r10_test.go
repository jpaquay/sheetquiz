package qr

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQREdgesR10CacheAndSanitizerEdges(t *testing.T) {
	cache := newPNGLRUCache(0)
	if cache.maxSize <= 0 {
		cache = newPNGLRUCacheWithByteLimit(-1, -1)
	}

	cache.put("key1", []byte("short-png"))
	if png, ok := cache.get("key1"); !ok || string(png) != "short-png" {
		t.Fatalf("expected cached png, got ok=%v, png=%q", ok, png)
	}

	// Test sanitizers with edge cases
	if sanitizeHost("  bad host@domain  ") != "" {
		t.Error("expected empty string for invalid host")
	}
	if sanitizePrefix("  //double-slash  ") != "" {
		t.Error("expected empty string for invalid prefix")
	}
	if sanitizePublicBaseURL("ftp://bad-scheme.com") != "" {
		t.Error("expected empty string for invalid public base URL scheme")
	}
}

func TestQREdgesR10ETagAndMatchLogic(t *testing.T) {
	etag := `"abc123etag"`
	if !ifNoneMatchMatches("*", etag) {
		t.Error("expected wildcard match to succeed")
	}
	if !ifNoneMatchMatches(`W/"abc123etag"`, etag) {
		t.Error("expected weak etag match to succeed")
	}
	if ifNoneMatchMatches(`"mismatch"`, etag) {
		t.Error("expected mismatch to return false")
	}
	if ifNoneMatchMatches("", etag) {
		t.Error("expected empty header to return false")
	}
}

func TestQREdgesR10HandlerAndConcurrentStress(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	roomCode := room.Code

	h := Handler(hub, "https://quiz.example.com")

	var wg sync.WaitGroup
	const workers = 8
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+roomCode+"/qr", nil)
				req.SetPathValue("code", roomCode)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("worker %d iter %d: expected status 200, got %d", id, j, rec.Code)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}
