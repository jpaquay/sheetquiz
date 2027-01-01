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

func r120QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r120",
		Title:   "QR R120 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR120SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.example.org:8080  "); host != "quiz.example.org:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.example.org:8080'", host)
	}
	if host := sanitizeHost("example.com:99999"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid port, got %q", host)
	}

	if prefix := sanitizePrefix("  /test-prefix/  "); prefix != "/test-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/test-prefix'", prefix)
	}
	if prefix := sanitizePrefix("//double-slash"); prefix != "" {
		t.Errorf("sanitizePrefix expected empty for double slash, got %q", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ123/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.test")

	urlStr := JoinURL(req, "", "XYZ123")
	want := "https://secure.quiz.test/?room=XYZ123"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR120HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r120QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "")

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
