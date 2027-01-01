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

func r148QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r148",
		Title:   "QR R148 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R148?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR148SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.external.domain:8080  "); host != "quiz.external.domain:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.external.domain:8080'", host)
	}
	if host := sanitizeHost("bad-host:0"); host != "" {
		t.Errorf("sanitizeHost expected empty for port 0, got %q", host)
	}

	if prefix := sanitizePrefix("  /r148-prefix/  "); prefix != "/r148-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r148-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ999/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.external")
	req.Header.Set("X-Forwarded-Prefix", "/r148-prefix")

	urlStr := JoinURL(req, "", "XYZ999")
	want := "https://secure.quiz.external/r148-prefix/?room=XYZ999"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR148HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r148QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r148-prefix")

	var wg sync.WaitGroup
	workers := 15
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
