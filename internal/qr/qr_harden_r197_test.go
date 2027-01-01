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

func r197QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r197-xyz",
		Title:   "QR R197 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R197?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR197SanitizationAndJoin(t *testing.T) {
	host := sanitizeHost("example.com:9000")
	if host != "example.com:9000" {
		t.Errorf("sanitizeHost = %q, want example.com:9000", host)
	}

	prefix := sanitizePrefix("/r197-prefix")
	if prefix != "/r197-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r197-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://example.com/r197")
	if pubBase != "https://example.com/r197" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://example.com/r197", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://example.com/r197-prefix/api/rooms/ROOM197/qr", nil)
	join := JoinURL(req, "https://example.com/r197", "ROOM197")
	if join != "https://example.com/r197/?room=ROOM197" {
		t.Errorf("JoinURL = %q, want https://example.com/r197/?room=ROOM197", join)
	}
}

func TestQRR197HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r197QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r197-prefix")

	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r197-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
