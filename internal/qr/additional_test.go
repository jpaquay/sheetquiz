package qr

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestPNGLRUCacheNonPositiveSize(t *testing.T) {
	c := newPNGLRUCache(0)
	c.put("a", []byte("1"))
	if v, ok := c.get("a"); !ok || string(v) != "1" {
		t.Fatal("expected fallback max size cache to work")
	}
}

func TestSanitizeHostAndPrefixEdgeCases(t *testing.T) {
	if got := sanitizeHost(""); got != "" {
		t.Fatalf("sanitizeHost empty = %q", got)
	}
	if got := sanitizeHost(string(make([]byte, 300))); got != "" {
		t.Fatalf("sanitizeHost oversized = %q", got)
	}
	if got := sanitizeHost("host\x01with-control"); got != "" {
		t.Fatalf("sanitizeHost control char = %q", got)
	}

	if got := sanitizePrefix(""); got != "" {
		t.Fatalf("sanitizePrefix empty = %q", got)
	}
	if got := sanitizePrefix(string(make([]byte, 200))); got != "" {
		t.Fatalf("sanitizePrefix oversized = %q", got)
	}
	if got := sanitizePrefix("prefix\nnewline"); got != "" {
		t.Fatalf("sanitizePrefix newline = %q", got)
	}
}

func TestHandlerInvalidMethodsAndRequests(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, ""))

	req := httptest.NewRequest(http.MethodPost, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /qr status = %d, want 405", rec.Code)
	}
}
