package qr

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r221QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r221-id",
		Title:   "QR R221 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R221?",
				Options:      []string{"Alpha", "Beta"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR221EdgesAndCache(t *testing.T) {
	// 1. Sanitization and URL helpers
	if hasUnsafeRuneExceptInvalidUTF8("safe-string") {
		t.Error("expected safe-string to be safe")
	}
	if hasUnsafeURLControl("http://example.com") {
		t.Error("expected valid URL without control chars")
	}

	host := sanitizeHost("secure.example.com:8443")
	if host != "secure.example.com:8443" {
		t.Errorf("sanitizeHost = %q", host)
	}

	prefix := sanitizePrefix("/r221-prefix")
	if prefix != "/r221-prefix" {
		t.Errorf("sanitizePrefix = %q", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://secure.example.com/r221")
	if pubBase != "https://secure.example.com/r221" {
		t.Errorf("sanitizePublicBaseURL = %q", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://secure.example.com/r221-prefix/api/rooms/CODE221/qr", nil)
	join := JoinURL(req, "https://secure.example.com/r221", "CODE221")
	if join != "https://secure.example.com/r221/?room=CODE221" {
		t.Errorf("JoinURL = %q", join)
	}

	etag := computeETag(join)
	if etag == "" {
		t.Error("computed empty etag")
	}
	if !ifNoneMatchMatches(etag, etag) {
		t.Error("ifNoneMatchMatches failed for matching etag")
	}

	// 2. LRU Cache edges
	cache := newPNGLRUCacheWithByteLimit(10, 1024*1024)
	cache.put("key1", []byte("png-data-1"))
	val, ok := cache.get("key1")
	if !ok || string(val) != "png-data-1" {
		t.Errorf("cache get failed: ok=%v, val=%s", ok, val)
	}
}

func TestQRR221HandlerConcurrencyRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r221QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r221-prefix")

	var wg sync.WaitGroup
	workers := 28
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r221-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
