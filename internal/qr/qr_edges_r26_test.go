package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQREdgesR26SanitizationAndCacheEdges(t *testing.T) {
	// Test sanitizeHost edges
	if sanitizeHost("") != "" {
		t.Error("expected empty for empty host")
	}
	if sanitizeHost(strings.Repeat("a", 300)) != "" {
		t.Error("expected empty for overly long host")
	}
	if sanitizeHost("foo,bar") != "foo" {
		t.Errorf("expected foo, got %q", sanitizeHost("foo,bar"))
	}
	if sanitizeHost("foo/bar") != "" {
		t.Error("expected empty for host with slash")
	}

	// Test sanitizePrefix edges
	if sanitizePrefix("") != "" {
		t.Error("expected empty for empty prefix")
	}
	if sanitizePrefix(strings.Repeat("a", 200)) != "" {
		t.Error("expected empty for overly long prefix")
	}
	if sanitizePrefix("foo,bar") != "" {
		t.Error("expected empty prefix without leading slash")
	}
	if sanitizePrefix("/foo/../bar") != "" {
		t.Error("expected empty prefix with traversal")
	}
	if sanitizePrefix("/foo/%2e%2e") != "" {
		t.Error("expected empty prefix with percent encoded traversal")
	}

	// Test sanitizePublicBaseURL edges
	if sanitizePublicBaseURL("ftp://example.com") != "" {
		t.Error("expected empty for invalid scheme")
	}
	if sanitizePublicBaseURL("https://example.com/%00") != "" {
		t.Error("expected empty for null byte in path")
	}

	// Test ifNoneMatchMatches edges
	etag := `"test-etag"`
	if !ifNoneMatchMatches("*", etag) {
		t.Error("expected * to match etag")
	}
	if !ifNoneMatchMatches(`W/"test-etag", "other"`, etag) {
		t.Error("expected weak etag match")
	}
	if ifNoneMatchMatches("", etag) {
		t.Error("expected false for empty header")
	}

	// Test cache LRU eviction with zero/negative params
	cache := newPNGLRUCacheWithByteLimit(1, 100)
	cache.put("key1", []byte("small"))
	cache.put("key2", []byte("also-small"))
	if _, ok := cache.get("key1"); ok {
		t.Error("expected key1 to be evicted")
	}
	if _, ok := cache.get("key2"); !ok {
		t.Error("expected key2 to be present")
	}
	// Test put oversize
	cache.put("oversize", []byte(strings.Repeat("x", 200)))
	if _, ok := cache.get("oversize"); ok {
		t.Error("expected oversize item not to be cached")
	}
}

func TestQREdgesR26HandlerEdges(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Test nil hub
	nilH := Handler(nil, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	nilH.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 for nil hub, got %d", rec.Code)
	}

	// Test method not allowed (POST)
	validH := Handler(hub, "")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	validH.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for POST, got %d", rec.Code)
	}

	// Test HEAD request
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	validH.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for HEAD, got %d", rec.Code)
	}

	// Test room not found
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/NONEXISTENT/qr", nil)
	req.SetPathValue("code", "NONEXISTENT")
	validH.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for missing room, got %d", rec.Code)
	}

	// Test If-None-Match 304 Not Modified
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)
	validH.ServeHTTP(rec, req)
	etag := rec.Header().Get("ETag")

	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req2.SetPathValue("code", room.Code)
	req2.Header.Set("If-None-Match", etag)
	validH.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Errorf("expected 304 Not Modified, got %d", rec2.Code)
	}

	// Test context cancellation during generation
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec3 := httptest.NewRecorder()
	req3 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
	req3.SetPathValue("code", room.Code)
	validH.ServeHTTP(rec3, req3)
}
