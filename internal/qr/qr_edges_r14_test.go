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

func TestQREdgesR14ByteLimitAndCacheUpdates(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(3, 20)
	cache.put("k1", []byte("1234567890")) // 10 bytes
	cache.put("k2", []byte("abcdefghij")) // 10 bytes (total 20)

	// Updating k1
	cache.put("k1", []byte("updated")) // 7 bytes
	if png, ok := cache.get("k1"); !ok || string(png) != "updated" {
		t.Fatalf("expected updated k1, got %v, %q", ok, png)
	}

	// Adding k3 (6 bytes) should exceed maxBytes (20), evicting LRU tail (k2)
	cache.put("k3", []byte("sixbyt"))
	if _, ok := cache.get("k2"); ok {
		t.Error("expected k2 to be evicted due to byte limit")
	}
}

func TestQREdgesR14HandlerMethodsAndErrors(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://quiz.example.com")

	// 1. Method not allowed (POST)
	reqPost := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
	reqPost.SetPathValue("code", room.Code)
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 Method Not Allowed, got %d", recPost.Code)
	}

	// 2. Nil hub (Service Unavailable)
	nilH := Handler(nil, "https://quiz.example.com")
	reqNil := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqNil.SetPathValue("code", room.Code)
	recNil := httptest.NewRecorder()
	nilH.ServeHTTP(recNil, reqNil)
	if recNil.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503 Service Unavailable, got %d", recNil.Code)
	}

	// 3. Room not found
	reqNotFound := httptest.NewRequest(http.MethodGet, "/api/rooms/NONEXISTENT/qr", nil)
	reqNotFound.SetPathValue("code", "NONEXISTENT")
	recNotFound := httptest.NewRecorder()
	h.ServeHTTP(recNotFound, reqNotFound)
	if recNotFound.Code != http.StatusNotFound {
		t.Errorf("expected 404 Not Found, got %d", recNotFound.Code)
	}

	// 4. Invalid room code length (> 32)
	longCode := strings.Repeat("A", 35)
	reqLongCode := httptest.NewRequest(http.MethodGet, "/api/rooms/"+longCode+"/qr", nil)
	reqLongCode.SetPathValue("code", longCode)
	recLongCode := httptest.NewRecorder()
	h.ServeHTTP(recLongCode, reqLongCode)
	if recLongCode.Code != http.StatusNotFound {
		t.Errorf("expected 404 for oversized room code, got %d", recLongCode.Code)
	}

	// 5. HEAD method
	reqHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	reqHead.SetPathValue("code", room.Code)
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Header().Get("Content-Type") != "image/png" {
		t.Errorf("expected 200 OK image/png for HEAD, got %d (%s)", recHead.Code, recHead.Header().Get("Content-Type"))
	}
}

func TestQREdgesR14SanitizersAndTraversal(t *testing.T) {
	badURLs := []string{
		"https://example.com/foo%0abar",
		"https://example.com/%2e%2e/etc",
		"https://example.com/foo\\bar",
		"ftp://example.com",
		"",
	}
	for _, u := range badURLs {
		if sanitizePublicBaseURL(u) != "" {
			t.Errorf("expected empty for dangerous/invalid public base URL: %q", u)
		}
	}
}
