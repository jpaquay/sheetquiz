package qr

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQREdgesR36DeepSanitizationAndCacheEdges(t *testing.T) {
	t.Run("sanitize_host_edge_cases", func(t *testing.T) {
		if sanitizeHost("") != "" {
			t.Error("expected empty")
		}
		if sanitizeHost(strings.Repeat("a", 254)) != "" {
			t.Error("expected empty for too long host")
		}
		if sanitizeHost("host\nwith\nnewlines") != "" {
			t.Error("expected empty for control chars")
		}
		if sanitizeHost("host,other.com") != "host" {
			t.Errorf("expected 'host', got %q", sanitizeHost("host,other.com"))
		}
	})

	t.Run("sanitize_prefix_edge_cases", func(t *testing.T) {
		if sanitizePrefix("") != "" {
			t.Error("expected empty")
		}
		if sanitizePrefix(strings.Repeat("/a", 70)) != "" {
			t.Error("expected empty for too long prefix")
		}
		if sanitizePrefix("/foo/../bar") != "" {
			t.Error("expected empty for dot-dot")
		}
		if sanitizePrefix("/foo/%2e%2e") != "" {
			t.Error("expected empty for encoded dot-dot")
		}
		if sanitizePrefix("no_leading_slash") != "" {
			t.Error("expected empty for missing leading slash")
		}
	})

	t.Run("sanitize_public_base_url_edges", func(t *testing.T) {
		if sanitizePublicBaseURL("ftp://example.com") != "" {
			t.Error("expected empty for ftp scheme")
		}
		if sanitizePublicBaseURL("https://example.com?query=1") != "" {
			t.Error("expected empty for query string")
		}
		if sanitizePublicBaseURL("https://example.com#fragment") != "" {
			t.Error("expected empty for fragment")
		}
		validURL := "https://" + strings.Repeat("sub.", 2) + "example.com/"
		cleaned := sanitizePublicBaseURL(validURL)
		if cleaned == "" {
			t.Errorf("expected valid base url, got empty for %q", validURL)
		}
	})

	t.Run("if_none_match_edge_cases", func(t *testing.T) {
		etag := `"1234567890abcdef"`
		if !ifNoneMatchMatches("*", etag) {
			t.Error("expected true for *")
		}
		if !ifNoneMatchMatches(`W/`+etag, etag) {
			t.Error("expected true for weak etag W/")
		}
		if !ifNoneMatchMatches(`other, `+etag+`, tag3`, etag) {
			t.Error("expected true for list containing etag")
		}
	})

	t.Run("lru_cache_zero_and_eviction", func(t *testing.T) {
		c := newPNGLRUCacheWithByteLimit(1, 100)
		c.put("k1", []byte(strings.Repeat("a", 50)))
		c.put("k2", []byte(strings.Repeat("b", 50)))
		if _, ok := c.get("k1"); ok {
			t.Error("expected k1 to be evicted")
		}
		if _, ok := c.get("k2"); !ok {
			t.Error("expected k2 present")
		}
	})
}

func TestQREdgesR36HandlerAndJoinURLEdges(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	t.Run("handler_head_method_and_errors", func(t *testing.T) {
		h := Handler(hub, "")

		// Method Not Allowed
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("expected 405, got %d", rec.Code)
		}

		// Room Not Found
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/rooms/NONEXISTENT/qr", nil)
		req.SetPathValue("code", "NONEXISTENT")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("expected 404, got %d", rec.Code)
		}

		// HEAD method success
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("expected 200 for HEAD, got %d", rec.Code)
		}

		// If-None-Match Not Modified
		etag := computeETag(JoinURL(req, "", room.Code))
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		req.Header.Set("If-None-Match", etag)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotModified {
			t.Errorf("expected 304, got %d", rec.Code)
		}
	})

	t.Run("join_url_with_trusted_proxy_headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-Forwarded-Host", "secure.example.com")
		req.Header.Set("X-Forwarded-Prefix", "/quiz")

		urlStr := JoinURL(req, "", room.Code)
		if !strings.HasPrefix(urlStr, "https://secure.example.com/quiz/?room=") {
			t.Errorf("unexpected join URL with proxy headers: %q", urlStr)
		}
	})
}
