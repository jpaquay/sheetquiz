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

func r116QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r116",
		Title:   "QR R116 Quiz",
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

func TestQRR116SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.example.com:443  "); host != "quiz.example.com:443" {
		t.Errorf("sanitizeHost = %q, want 'quiz.example.com:443'", host)
	}
	if host := sanitizeHost("example.com:99999"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid port, got %q", host)
	}

	if prefix := sanitizePrefix("  /quiz-prefix/  "); prefix != "/quiz-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/quiz-prefix'", prefix)
	}
	if prefix := sanitizePrefix("/bad%2epath"); prefix != "" {
		t.Errorf("sanitizePrefix expected empty for traversal prefix, got %q", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC987/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.org")

	urlStr := JoinURL(req, "", "ABC987")
	want := "https://secure.quiz.org/?room=ABC987"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR116HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r116QRQuiz())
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
