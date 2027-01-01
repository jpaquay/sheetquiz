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

func r181QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r181",
		Title:   "QR R181 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R181?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR181ETagAndMatchEdges(t *testing.T) {
	urlStr := "https://quiz.example.internal/?room=ABC123"
	etag := computeETag(urlStr)
	if etag == "" {
		t.Error("computed empty ETag")
	}

	if !ifNoneMatchMatches("*", etag) {
		t.Error("expected true for wildcard * in If-None-Match")
	}
	if !ifNoneMatchMatches(etag, etag) {
		t.Error("expected true for exact ETag match")
	}
	if !ifNoneMatchMatches("W/"+etag+", \"other\"", etag) {
		t.Error("expected true for weak ETag match in list")
	}
	if ifNoneMatchMatches("\"wrong-etag\"", etag) {
		t.Error("expected false for mismatching ETag")
	}
	if ifNoneMatchMatches("", etag) {
		t.Error("expected false for empty If-None-Match header")
	}
}

func TestQRR181HandlerAndCacheConcurrentRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r181QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r181-prefix")

	var wg sync.WaitGroup
	workers := 16
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r181-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
