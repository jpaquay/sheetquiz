package qr

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestQRHardenR103Edges(t *testing.T) {
	t.Run("unsafe_runes_and_url_control", func(t *testing.T) {
		if !hasUnsafeRuneExceptInvalidUTF8("test\x00rune") {
			t.Error("expected control char to be unsafe")
		}
		if !hasUnsafeURLControl("url\r\ncontrol") {
			t.Error("expected URL control chars to be unsafe")
		}
	})

	t.Run("sanitize_host_and_prefix", func(t *testing.T) {
		if sanitizeHost("host:8080") != "host:8080" {
			t.Errorf("sanitizeHost = %q", sanitizeHost("host:8080"))
		}
		if sanitizeHost("host/path") != "" {
			t.Error("expected host with slash to be rejected")
		}

		if sanitizePrefix("/valid/path/") != "/valid/path" {
			t.Errorf("sanitizePrefix = %q", sanitizePrefix("/valid/path/"))
		}
		if sanitizePrefix("invalid-no-leading-slash") != "" {
			t.Error("expected prefix without leading slash to be rejected")
		}
	})

	t.Run("compute_etag_non_empty", func(t *testing.T) {
		etag := computeETag("https://example.com/?room=ROOM103")
		if etag == "" || etag[0] != '"' {
			t.Errorf("invalid etag: %q", etag)
		}
	})

	t.Run("png_lru_cache_eviction_and_limits", func(t *testing.T) {
		cache := newPNGLRUCacheWithByteLimit(3, 1024)
		cache.put("k1", []byte("png1"))
		cache.put("k2", []byte("png2"))
		cache.put("k3", []byte("png3"))

		if v, ok := cache.get("k1"); !ok || string(v) != "png1" {
			t.Error("expected k1 to be cached")
		}

		// Inserting 4th item should evict LRU (k2)
		cache.put("k4", []byte("png4"))
		if _, ok := cache.get("k2"); ok {
			t.Error("expected k2 to be evicted")
		}
	})

	t.Run("handler_method_not_allowed", func(t *testing.T) {
		handler := Handler(nil, "https://example.com")
		req := httptest.NewRequest(http.MethodPost, "/qr/ROOM103", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("expected status 405 Method Not Allowed, got %d", rec.Code)
		}
	})
}
