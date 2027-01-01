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

func r229QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r229-id",
		Title:   "QR R229 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R229?",
				Options:      []string{"OptionA", "OptionB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR229EdgesAndCache(t *testing.T) {
	// 1. Sanitization and URL helpers
	if hasUnsafeRuneExceptInvalidUTF8("safe-r229") {
		t.Error("expected safe-r229 to be safe")
	}
	if hasUnsafeURLControl("http://example.com/r229") {
		t.Error("expected valid URL without control chars")
	}

	host := sanitizeHost("secure.example.org:8443")
	if host != "secure.example.org:8443" {
		t.Errorf("sanitizeHost = %q", host)
	}

	prefix := sanitizePrefix("/r229-prefix")
	if prefix != "/r229-prefix" {
		t.Errorf("sanitizePrefix = %q", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://secure.example.org/r229")
	if pubBase != "https://secure.example.org/r229" {
		t.Errorf("sanitizePublicBaseURL = %q", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://secure.example.org/r229-prefix/api/rooms/ROOM229/qr", nil)
	join := JoinURL(req, "https://secure.example.org/r229", "ROOM229")
	if join != "https://secure.example.org/r229/?room=ROOM229" {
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
	cache := newPNGLRUCacheWithByteLimit(20, 2048*2048)
	cache.put("key-r229", []byte("png-data-r229"))
	val, ok := cache.get("key-r229")
	if !ok || string(val) != "png-data-r229" {
		t.Errorf("cache get failed: ok=%v, val=%s", ok, val)
	}
}

func TestQRR229HandlerConcurrencyRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r229QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r229-prefix")

	var wg sync.WaitGroup
	workers := 35
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r229-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("unexpected status code: %d", rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
