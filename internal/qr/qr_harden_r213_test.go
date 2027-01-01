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

func r213QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r213-id",
		Title:   "QR R213 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R213?",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR213SanitizationAndJoin(t *testing.T) {
	host := sanitizeHost("secure.example.com:8443")
	if host != "secure.example.com:8443" {
		t.Errorf("sanitizeHost = %q, want secure.example.com:8443", host)
	}

	prefix := sanitizePrefix("/r213-prefix")
	if prefix != "/r213-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r213-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://secure.example.com/r213")
	if pubBase != "https://secure.example.com/r213" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://secure.example.com/r213", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://secure.example.com/r213-prefix/api/rooms/ROOM213/qr", nil)
	join := JoinURL(req, "https://secure.example.com/r213", "ROOM213")
	if join != "https://secure.example.com/r213/?room=ROOM213" {
		t.Errorf("JoinURL = %q, want %q", join, "https://secure.example.com/r213/?room=ROOM213")
	}
}

func TestQRR213HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r213QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r213-prefix")

	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r213-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
