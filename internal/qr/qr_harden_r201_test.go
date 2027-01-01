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

func r201QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r201-xyz",
		Title:   "QR R201 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R201?",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR201SanitizationAndJoin(t *testing.T) {
	host := sanitizeHost("example.com:8080")
	if host != "example.com:8080" {
		t.Errorf("sanitizeHost = %q, want example.com:8080", host)
	}

	prefix := sanitizePrefix("/r201-prefix")
	if prefix != "/r201-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r201-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://example.com/r201")
	if pubBase != "https://example.com/r201" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://example.com/r201", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://example.com/r201-prefix/api/rooms/ROOM201/qr", nil)
	join := JoinURL(req, "https://example.com/r201", "ROOM201")
	if join != "https://example.com/r201/?room=ROOM201" {
		t.Errorf("JoinURL = %q, want %q", join, "https://example.com/r201/?room=ROOM201")
	}
}

func TestQRR201HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r201QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r201-prefix")

	var wg sync.WaitGroup
	workers := 32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r201-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
