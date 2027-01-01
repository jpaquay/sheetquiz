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

func r189QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r189",
		Title:   "QR R189 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R189?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR189SanitizerAndCacheEdges(t *testing.T) {
	host := sanitizeHost("example.com:443")
	if host != "example.com:443" {
		t.Errorf("sanitizeHost = %q, want example.com:443", host)
	}

	prefix := sanitizePrefix("/r189-prefix")
	if prefix != "/r189-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r189-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://example.com/r189")
	if pubBase != "https://example.com/r189" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://example.com/r189", pubBase)
	}
}

func TestQRR189HandlerConcurrentRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r189QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r189-prefix")

	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r189-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
