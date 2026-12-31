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

func TestQREdgesR34SanitizationAndCacheStress(t *testing.T) {
	t.Run("sanitize_host_and_prefix_repeat", func(t *testing.T) {
		hostInput := strings.Repeat("sub", 5) + ".example.net:8080"
		cleanedHost := sanitizeHost(hostInput)
		if cleanedHost == "" {
			t.Error("expected cleaned host")
		}

		prefixInput := "/" + strings.Repeat("segment", 3) + "/"
		cleanedPrefix := sanitizePrefix(prefixInput)
		if cleanedPrefix == "" {
			t.Error("expected cleaned prefix")
		}
	})

	t.Run("lru_cache_concurrent_stress", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(64, 20480)
		var wg sync.WaitGroup
		for i := 0; i < 40; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				key := strings.Repeat("qr-key-r34-", idx%5+1) + string(rune('a'+idx%26))
				val := []byte(strings.Repeat("png-bytes-r34", idx%3+1))
				cache.put(key, val)
				_, _ = cache.get(key)
			}(i)
		}
		wg.Wait()
	})
}

func TestQREdgesR34HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	baseURL := "https://" + strings.Repeat("sheetquiz", 2) + ".example.net"
	h := Handler(hub, baseURL)
	if h == nil {
		t.Fatal("expected handler")
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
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
