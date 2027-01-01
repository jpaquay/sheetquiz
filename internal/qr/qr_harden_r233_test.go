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

func r233QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r233-id",
		Title:   "QR R233 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R233?",
				Options:      []string{"Opt1", "Opt2"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR233EdgesAndCache(t *testing.T) {
	// 1. Sanitization helpers
	if hasUnsafeRuneExceptInvalidUTF8("safe-r233-string") {
		t.Error("expected safe string")
	}
	if hasUnsafeURLControl("https://example.com/r233") {
		t.Error("expected URL without control chars")
	}

	host := sanitizeHost("quiz.example.com:9000")
	if host != "quiz.example.com:9000" {
		t.Errorf("sanitizeHost = %q", host)
	}

	prefix := sanitizePrefix("/r233-prefix")
	if prefix != "/r233-prefix" {
		t.Errorf("sanitizePrefix = %q", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://quiz.example.com/r233")
	if pubBase != "https://quiz.example.com/r233" {
		t.Errorf("sanitizePublicBaseURL = %q", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/r233-prefix/api/rooms/ROOM233/qr", nil)
	join := JoinURL(req, "https://quiz.example.com/r233", "ROOM233")
	if join != "https://quiz.example.com/r233/?room=ROOM233" {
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
	cache := newPNGLRUCacheWithByteLimit(15, 1024*1024)
	cache.put("key-r233", []byte("png-bytes-r233"))
	val, ok := cache.get("key-r233")
	if !ok || string(val) != "png-bytes-r233" {
		t.Errorf("cache get failed: ok=%v, val=%s", ok, val)
	}
}

func TestQRR233HandlerConcurrencyRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r233QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r233-prefix")

	var wg sync.WaitGroup
	workers := 40
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r233-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("unexpected status code: %d", rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
