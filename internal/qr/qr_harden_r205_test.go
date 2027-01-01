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

func r205QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r205-id",
		Title:   "QR R205 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R205?",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR205SanitizationAndJoin(t *testing.T) {
	host := sanitizeHost("example.com:9000")
	if host != "example.com:9000" {
		t.Errorf("sanitizeHost = %q, want example.com:9000", host)
	}

	prefix := sanitizePrefix("/r205-prefix")
	if prefix != "/r205-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r205-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://example.com/r205")
	if pubBase != "https://example.com/r205" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://example.com/r205", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://example.com/r205-prefix/api/rooms/ROOM205/qr", nil)
	join := JoinURL(req, "https://example.com/r205", "ROOM205")
	if join != "https://example.com/r205/?room=ROOM205" {
		t.Errorf("JoinURL = %q, want %q", join, "https://example.com/r205/?room=ROOM205")
	}
}

func TestQRR205HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r205QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r205-prefix")

	var wg sync.WaitGroup
	workers := 24
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r205-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
