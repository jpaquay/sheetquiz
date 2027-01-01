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

func r136QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r136",
		Title:   "QR R136 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R136?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR136SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.internal.local:8080  "); host != "quiz.internal.local:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.internal.local:8080'", host)
	}
	if host := sanitizeHost("bad-host:999999"); host != "" {
		t.Errorf("sanitizeHost expected empty for out-of-range port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r136-prefix  "); prefix != "/r136-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r136-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ789/qr", nil)
	req.RemoteAddr = "127.0.0.1:4321"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.internal")
	req.Header.Set("X-Forwarded-Prefix", "/r136-prefix")

	urlStr := JoinURL(req, "", "XYZ789")
	want := "https://secure.quiz.internal/r136-prefix/?room=XYZ789"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR136HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r136QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r136-prefix")

	var wg sync.WaitGroup
	workers := 20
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
