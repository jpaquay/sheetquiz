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

func TestQREdgesR31SanitizationAndRepeat(t *testing.T) {
	t.Run("sanitize_public_base_url_repeat", func(t *testing.T) {
		repeatDomain := strings.Repeat("sub", 4) + ".example.com"
		rawURL := "https://" + repeatDomain + "/" + strings.Repeat("path", 2)
		cleaned := sanitizePublicBaseURL(rawURL)
		if cleaned == "" {
			t.Errorf("expected non-empty cleaned URL for %q", rawURL)
		}

		badURL := "https://" + strings.Repeat("a", 600) + ".com"
		if sanitizePublicBaseURL(badURL) != "" {
			t.Error("expected empty for overly long URL")
		}
	})

	t.Run("qr_cache_concurrency_repeat_keys", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(32, 10240)
		var wg sync.WaitGroup
		for i := 0; i < 25; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				k := strings.Repeat("qr-key-", idx%4+1) + string(rune('a'+idx%26))
				v := []byte(strings.Repeat("pngdata", idx%3+1))
				cache.put(k, v)
				_, _ = cache.get(k)
			}(i)
		}
		wg.Wait()
	})
}

func TestQREdgesR31HandlerRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	baseURL := "https://" + strings.Repeat("quiz", 2) + ".example.com"
	h := Handler(hub, baseURL)
	if h == nil {
		t.Fatal("expected non-nil handler")
	}

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			h.ServeHTTP(rec, req)
		}(i)
	}
	wg.Wait()
}
