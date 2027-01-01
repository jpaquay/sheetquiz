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

func TestQRHardenR81ConcurrentHelpersAndSanitizersRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 40
	iterations := 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = hasUnsafeRuneExceptInvalidUTF8("https://example.com/café\x00")
				_ = hasUnsafeURLControl("https://example.com/\u202eabc")

				_ = sanitizeHost("quiz.example.com:8443")
				_ = sanitizeHost("\u202eevil.com")

				_ = sanitizePrefix("/app/v1/")
				_ = sanitizePrefix("/app/../admin")

				_ = sanitizePublicBaseURL("https://quiz.example.com/app/")
				_ = sanitizePublicBaseURL("https://quiz.example.com#fragment")

				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/ABCD/qr", nil)
				req.Host = "quiz.example.com"
				_ = JoinURL(req, "https://quiz.example.com/app/", "ABCD")

				_ = computeETag("https://quiz.example.com/?room=ABCD")
				_ = ifNoneMatchMatches(`W/"etag123"`, "etag123")
			}
		}(i)
	}
	wg.Wait()
}

func TestQRHardenR81PNGLRUCacheConcurrencyAndLimits(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(10, 1024)

	var wg sync.WaitGroup
	workers := 20
	itemsPerWorker := 30

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < itemsPerWorker; j++ {
				key := strings.Repeat("k", (w+j)%10+1)
				pngData := []byte(strings.Repeat("p", 16))
				cache.put(key, pngData)
				_, _ = cache.get(key)
			}
		}(i)
	}
	wg.Wait()
}

func TestQRHardenR81HandlerEdgeCasesAndETag(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, "https://quiz.example.com/app/"))

	// Request with invalid method (POST)
	req := httptest.NewRequest(http.MethodPost, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 Method Not Allowed, got %d", rec.Code)
	}

	// Request with oversized room code -> 404
	longCode := strings.Repeat("A", 64)
	req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+longCode+"/qr", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for oversized code, got %d", rec.Code)
	}

	// Request with valid room code and ETag caching
	req = httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}

	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header in response")
	}

	// Conditional request with If-None-Match
	req2 := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec2.Code)
	}
}

func TestQRHardenR81SanitizeHostAndPrefixBoundaries(t *testing.T) {
	hostCases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_ipv4", "192.168.1.100:8080", "192.168.1.100:8080"},
		{"invalid_port_alpha", "example.com:abc", ""},
		{"invalid_port_overflow", "example.com:70000", ""},
		{"invalid_port_zero", "example.com:0", ""},
	}
	for _, tc := range hostCases {
		t.Run("host_"+tc.name, func(t *testing.T) {
			if got := sanitizeHost(tc.in); got != tc.want {
				t.Fatalf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	prefixCases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_root_sub", "/app/sub/", "/app/sub"},
		{"missing_leading", "app/sub", ""},
		{"dot_segment", "/app/../sub", ""},
	}
	for _, tc := range prefixCases {
		t.Run("prefix_"+tc.name, func(t *testing.T) {
			if got := sanitizePrefix(tc.in); got != tc.want {
				t.Fatalf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
