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

func r225QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r225-id",
		Title:   "QR R225 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R225?",
				Options:      []string{"ChoiceA", "ChoiceB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR225EdgesAndCache(t *testing.T) {
	// 1. Sanitization and URL helpers
	if hasUnsafeRuneExceptInvalidUTF8("safe-r225") {
		t.Error("expected safe-r225 to be safe")
	}
	if hasUnsafeURLControl("http://example.com/r225") {
		t.Error("expected valid URL without control chars")
	}

	host := sanitizeHost("secure.example.org:8443")
	if host != "secure.example.org:8443" {
		t.Errorf("sanitizeHost = %q", host)
	}

	prefix := sanitizePrefix("/r225-prefix")
	if prefix != "/r225-prefix" {
		t.Errorf("sanitizePrefix = %q", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://secure.example.org/r225")
	if pubBase != "https://secure.example.org/r225" {
		t.Errorf("sanitizePublicBaseURL = %q", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://secure.example.org/r225-prefix/api/rooms/ROOM225/qr", nil)
	join := JoinURL(req, "https://secure.example.org/r225", "ROOM225")
	if join != "https://secure.example.org/r225/?room=ROOM225" {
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
	cache := newPNGLRUCacheWithByteLimit(15, 2048*2048)
	cache.put("key-r225", []byte("png-data-r225"))
	val, ok := cache.get("key-r225")
	if !ok || string(val) != "png-data-r225" {
		t.Errorf("cache get failed: ok=%v, val=%s", ok, val)
	}
}

func TestQRR225HandlerConcurrencyRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r225QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r225-prefix")

	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r225-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("unexpected status code: %d", rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
