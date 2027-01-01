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

func r237QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r237-id",
		Title:   "QR R237 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R237?",
				Options:      []string{"OptionX", "OptionY"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestQRR237EdgesAndCache(t *testing.T) {
	// 1. Sanitization helpers
	if hasUnsafeRuneExceptInvalidUTF8("safe-r237-string") {
		t.Error("expected safe string")
	}
	if hasUnsafeURLControl("https://example.com/r237") {
		t.Error("expected URL without control chars")
	}

	host := sanitizeHost("quiz.example.com:8080")
	if host != "quiz.example.com:8080" {
		t.Errorf("sanitizeHost = %q", host)
	}

	prefix := sanitizePrefix("/r237-prefix")
	if prefix != "/r237-prefix" {
		t.Errorf("sanitizePrefix = %q", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://quiz.example.com/r237")
	if pubBase != "https://quiz.example.com/r237" {
		t.Errorf("sanitizePublicBaseURL = %q", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/r237-prefix/api/rooms/ROOM237/qr", nil)
	join := JoinURL(req, "https://quiz.example.com/r237", "ROOM237")
	if join != "https://quiz.example.com/r237/?room=ROOM237" {
		t.Errorf("JoinURL = %q", join)
	}

	etag := computeETag(join)
	if etag == "" {
		t.Error("computed empty etag")
	}
	if !ifNoneMatchMatches(etag, etag) {
		t.Error("ifNoneMatchMatches failed")
	}

	// 2. Cache byte limit and LRU operations
	cache := newPNGLRUCacheWithByteLimit(20, 1024*1024)
	cache.put("key-r237", []byte("png-bytes-r237"))
	val, ok := cache.get("key-r237")
	if !ok || string(val) != "png-bytes-r237" {
		t.Errorf("cache get failed: ok=%v, val=%s", ok, val)
	}
}

func TestQRR237HandlerConcurrencyRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r237QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r237-prefix")

	var wg sync.WaitGroup
	workers := 45
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r237-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("unexpected status code: %d", rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
