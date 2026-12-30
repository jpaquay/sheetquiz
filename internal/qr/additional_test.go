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

func TestPNGLRUCacheUpdateAndEvict(t *testing.T) {
	c := newPNGLRUCache(2)
	c.put("a", []byte("1"))
	c.put("b", []byte("2"))
	// Updating existing key refreshes value and moves it to front.
	c.put("a", []byte("1-updated"))
	if v, ok := c.get("a"); !ok || string(v) != "1-updated" {
		t.Fatalf("got (%q, %v), want (1-updated, true)", v, ok)
	}
	// Inserting "c" should evict least-recently-used "b", leaving "a" and "c".
	c.put("c", []byte("3"))
	if _, ok := c.get("b"); ok {
		t.Fatal("expected key b to be evicted")
	}
	if _, ok := c.get("a"); !ok {
		t.Fatal("expected key a to remain")
	}
	if _, ok := c.get("c"); !ok {
		t.Fatal("expected key c to remain")
	}
}

func TestSanitizePublicBaseURLAndHostAdditional(t *testing.T) {
	for _, bad := range []string{
		"",
		"ftp://quiz.example.com",
		"https://user:pass@quiz.example.com",
		"https://quiz.example.com?q=1",
		"https://quiz.example.com#frag",
		"https://quiz.example.com/\x01bad",
		"https://quiz.example.com/" + string(make([]byte, maxPublicBaseURLLen)),
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}
	if got := sanitizePublicBaseURL("https://quiz.example.com/sub///"); got != "https://quiz.example.com/sub" {
		t.Fatalf("sanitizePublicBaseURL valid = %q", got)
	}
	if got := sanitizeHost("quiz.example.com, proxy.internal"); got != "quiz.example.com" {
		t.Fatalf("sanitizeHost comma list = %q", got)
	}
	if got := sanitizeHost("[invalid-ipv6"); got != "" {
		t.Fatalf("sanitizeHost invalid ipv6 = %q", got)
	}
	if got := sanitizeHost("example.com:notaport"); got != "" {
		t.Fatalf("sanitizeHost invalid port = %q", got)
	}
}

func TestHandlerDirectEdgeCasesAndIfNoneMatch(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://quiz.example.com")

	// Empty path value -> 404.
	recEmpty := httptest.NewRecorder()
	h.ServeHTTP(recEmpty, httptest.NewRequest(http.MethodGet, "/api/rooms//qr", nil))
	if recEmpty.Code != http.StatusNotFound {
		t.Fatalf("empty room code status = %d, want 404", recEmpty.Code)
	}

	// Oversized room code -> 404.
	reqBig := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	reqBig.SetPathValue("code", "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	recBig := httptest.NewRecorder()
	h.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusNotFound {
		t.Fatalf("oversized room code status = %d, want 404", recBig.Code)
	}

	// Valid GET followed by wildcard and weak ETag 304 and HEAD 200.
	req1 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req1.SetPathValue("code", room.Code)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET qr status = %d, want 200", rec1.Code)
	}
	etag := rec1.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header")
	}
	for _, inm := range []string{"*", `W/` + etag, `"other", ` + etag} {
		req304 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		req304.SetPathValue("code", room.Code)
		req304.Header.Set("If-None-Match", inm)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q status = %d, want 304", inm, rec304.Code)
		}
	}
	if ifNoneMatchMatches(`"no-match"`, etag) {
		t.Fatal("expected mismatching If-None-Match to return false")
	}

	reqHead := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	reqHead.SetPathValue("code", room.Code)
	recHead := httptest.NewRecorder()
	h.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("HEAD qr unexpected response: code=%d body=%d ct=%q", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Type"))
	}
}
