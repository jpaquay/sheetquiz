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

func r173QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r173",
		Title:   "QR R173 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R173?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR173SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.test.local:8080  "); host != "quiz.test.local:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.test.local:8080'", host)
	}
	if host := sanitizeHost("invalid:port:spec"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r173-prefix/  "); prefix != "/r173-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r173-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC789/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.test")
	req.Header.Set("X-Forwarded-Prefix", "/r173-prefix")

	urlStr := JoinURL(req, "", "ABC789")
	want := "https://secure.quiz.test/r173-prefix/?room=ABC789"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR173HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r173QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r173-prefix")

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
