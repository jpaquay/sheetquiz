package qr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQREdgesR28SanitizationAndCacheEdges(t *testing.T) {
	t.Run("sanitize_host_r28", func(t *testing.T) {
		h1 := strings.Repeat("sub.", 5) + "example.com"
		if sanitizeHost(h1) == "" {
			t.Errorf("expected valid host for %q", h1)
		}

		badHost := strings.Repeat("a", 300)
		if sanitizeHost(badHost) != "" {
			t.Error("expected empty for overly long host")
		}
	})

	t.Run("sanitize_prefix_r28", func(t *testing.T) {
		p1 := "/" + strings.Repeat("room/", 3) + "index"
		if sanitizePrefix(p1) == "" {
			t.Errorf("expected valid prefix for %q", p1)
		}

		badPrefix := "/foo/../bar"
		if sanitizePrefix(badPrefix) != "" {
			t.Error("expected empty for path traversal prefix")
		}
	})

	t.Run("png_lru_cache_concurrent_race", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(10, 5000)
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				key := strings.Repeat("k", idx%5+1)
				val := []byte(strings.Repeat("data", idx%3+1))
				cache.put(key, val)
				_, _ = cache.get(key)
			}(i)
		}
		wg.Wait()
	})
}

func TestQREdgesR28HandlerAndRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://"+strings.Repeat("quiz", 2)+".example.com")
	if h == nil {
		t.Fatal("expected non-nil QR handler")
	}

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			h.ServeHTTP(rec, req)
		}()
	}
	wg.Wait()
}
