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

func r177QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r177",
		Title:   "QR R177 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R177?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR177SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.example.internal:9000  "); host != "quiz.example.internal:9000" {
		t.Errorf("sanitizeHost = %q, want 'quiz.example.internal:9000'", host)
	}
	if host := sanitizeHost("bad:host:spec"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid spec, got %q", host)
	}

	if prefix := sanitizePrefix("  /r177-prefix/  "); prefix != "/r177-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r177-prefix'", prefix)
	}

	if pub := sanitizePublicBaseURL("  https://quiz.example.internal/base/  "); pub != "https://quiz.example.internal/base" {
		t.Errorf("sanitizePublicBaseURL = %q", pub)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ789/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.example")
	req.Header.Set("X-Forwarded-Prefix", "/r177-prefix")

	urlStr := JoinURL(req, "", "XYZ789")
	want := "https://secure.quiz.example/r177-prefix/?room=XYZ789"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR177HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r177QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r177-prefix")

	var wg sync.WaitGroup
	workers := 16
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
