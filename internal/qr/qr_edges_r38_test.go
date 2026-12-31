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

func TestQREdgesR38SanitizeAndCacheConcurrency(t *testing.T) {
	t.Run("sanitize_public_base_url_variants", func(t *testing.T) {
		cases := map[string]string{
			"http://example.com:8080/":    "http://example.com:8080",
			"https://sub.domain.org/path": "https://sub.domain.org/path",
			"invalid-url":                 "",
			"":                            "",
		}
		for raw, expected := range cases {
			if got := sanitizePublicBaseURL(raw); got != expected {
				t.Errorf("sanitizePublicBaseURL(%q) = %q, expected %q", raw, got, expected)
			}
		}
	})

	t.Run("concurrent_lru_cache_stress", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(2, 2048)
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func(n int) {
				defer wg.Done()
				key := "key-" + string(rune('A'+(n%5)))
				val := []byte(strings.Repeat("data", n+1))
				cache.put(key, val)
				cache.get(key)
			}(i)
		}
		wg.Wait()
	})
}

func TestQREdgesR38HandlerAndConditionalRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://example.com")

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			req.SetPathValue("code", room.Code)
			if idx%2 == 0 {
				req.Header.Set("X-Forwarded-Host", "proxy.example.com")
				req.Header.Set("X-Forwarded-Proto", "https")
			}
			if idx%3 == 0 {
				req.Header.Set("If-None-Match", `"some-etag"`)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
		}(i)
	}
	wg.Wait()
}
