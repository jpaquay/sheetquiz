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

func TestQRHardenR87EdgeCasesAndControlRunes(t *testing.T) {
	if !hasUnsafeRuneExceptInvalidUTF8("hello\u202e world") {
		t.Fatal("expected unsafe rune for RLO character")
	}
	if !hasUnsafeRuneExceptInvalidUTF8("line\u2028separator") {
		t.Fatal("expected unsafe rune for Zl line separator")
	}
	if !hasUnsafeRuneExceptInvalidUTF8("paragraph\u2029separator") {
		t.Fatal("expected unsafe rune for Zp paragraph separator")
	}
	if hasUnsafeRuneExceptInvalidUTF8("clean string 123!") {
		t.Fatal("expected clean string to have no unsafe runes")
	}

	if sanitizeHost("") != "" {
		t.Fatal("empty host should sanitize to empty")
	}
	if sanitizeHost("host,other") != "host" {
		t.Fatalf("expected host from comma-separated, got %q", sanitizeHost("host,other"))
	}
	if sanitizeHost("abc:99999") != "" {
		t.Fatal("out of range port should sanitize to empty")
	}
	if sanitizeHost("abc:-1") != "" {
		t.Fatal("negative port should sanitize to empty")
	}

	if sanitizePrefix("") != "" {
		t.Fatal("empty prefix should sanitize to empty")
	}
	if sanitizePrefix("/prefix/,other") != "/prefix" {
		t.Fatalf("expected /prefix, got %q", sanitizePrefix("/prefix/,other"))
	}
	if sanitizePrefix("not-starting-with-slash") != "" {
		t.Fatal("prefix without leading slash should sanitize to empty")
	}

	if sanitizePublicBaseURL("ftp://example.com") != "" {
		t.Fatal("ftp scheme should sanitize to empty")
	}
	if sanitizePublicBaseURL("https://example.com?query=1") != "" {
		t.Fatal("url with query should sanitize to empty")
	}
}

func TestQRHardenR87IfNoneMatchVariants(t *testing.T) {
	etag := `"test-etag-123"`
	if !ifNoneMatchMatches(`*`, etag) {
		t.Fatal("wildcard * should match")
	}
	if !ifNoneMatchMatches(`W/"test-etag-123", "other"`, etag) {
		t.Fatal("weak ETag matching W/ should match")
	}
	if ifNoneMatchMatches(`"different-etag"`, etag) {
		t.Fatal("different ETag should not match")
	}
	if ifNoneMatchMatches("", etag) {
		t.Fatal("empty header should not match")
	}
	if ifNoneMatchMatches(strings.Repeat("a,b,", 2000), etag) {
		t.Fatal("oversized header should not match")
	}
}

func TestQRHardenR87ConcurrentRaceStress(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, "https://quiz.example.com/app/"))

	var wg sync.WaitGroup
	workers := 32
	iterations := 40

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				methods := []string{http.MethodGet, http.MethodHead, http.MethodPost}
				m := methods[(workerID+j)%len(methods)]
				req := httptest.NewRequest(m, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
				req.Host = "quiz.example.com"
				if j%2 == 0 {
					req.Header.Set("X-Forwarded-Host", "proxy.example.com")
					req.Header.Set("X-Forwarded-Proto", "https")
					req.Header.Set("X-Forwarded-Prefix", "/custom-prefix")
					req.RemoteAddr = "127.0.0.1:1234"
				}
				if j%3 == 0 {
					req.Header.Set("If-None-Match", computeETag("https://quiz.example.com/app/?room="+room.Code))
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
			}
		}(i)
	}
	wg.Wait()
}
