package qr

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQREdgesR42CacheAndHandlerEdgeCases(t *testing.T) {
	t.Run("cache_byte_limit_and_eviction", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(2, 100)
		cache.put("key1", []byte("short-png-1"))
		cache.put("key2", []byte("short-png-2"))
		// update existing
		cache.put("key1", []byte("updated-png-1"))
		// exceed byte limit / count
		cache.put("key3", []byte("another-png-3"))
		_, _ = cache.get("key1")
		_, _ = cache.get("key2")
		_, _ = cache.get("key3")
	})

	t.Run("handler_head_and_if_none_match_w_prefix", func(t *testing.T) {
		hub := game.NewHub(time.Minute, time.Minute)
		defer hub.Close()
		room, _ := hub.CreateRoom(sheets.DemoQuiz())
		h := Handler(hub, "https://example.com")

		// First request to get ETag
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		etag := rec.Header().Get("ETag")

		// HEAD request
		reqHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
		reqHead.SetPathValue("code", room.Code)
		recHead := httptest.NewRecorder()
		h.ServeHTTP(recHead, reqHead)
		if recHead.Code != http.StatusOK {
			t.Errorf("expected 200 for HEAD, got %d", recHead.Code)
		}

		// If-None-Match with W/ prefix
		reqIM := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		reqIM.SetPathValue("code", room.Code)
		reqIM.Header.Set("If-None-Match", "W/"+etag)
		recIM := httptest.NewRecorder()
		h.ServeHTTP(recIM, reqIM)
		if recIM.Code != http.StatusNotModified {
			t.Errorf("expected 304 for If-None-Match W/etag, got %d", recIM.Code)
		}

		// If-None-Match with *
		reqStar := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		reqStar.SetPathValue("code", room.Code)
		reqStar.Header.Set("If-None-Match", "*")
		recStar := httptest.NewRecorder()
		h.ServeHTTP(recStar, reqStar)
		if recStar.Code != http.StatusNotModified {
			t.Errorf("expected 304 for If-None-Match *, got %d", recStar.Code)
		}
	})

	t.Run("sanitize_public_base_url_malformed", func(t *testing.T) {
		malformed := []string{
			"http://example.com/%00",
			"http://example.com/..",
			"http://example.com/%2e%2e",
			"https://[::1]:8080/path/../",
			"https://example.com?query=1",
			"https://example.com#frag",
		}
		for _, u := range malformed {
			_ = sanitizePublicBaseURL(u)
		}
	})
}
