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

func r124QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r124",
		Title:   "QR R124 Quiz",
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

func TestQRR124SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.test.org:9000  "); host != "quiz.test.org:9000" {
		t.Errorf("sanitizeHost = %q, want 'quiz.test.org:9000'", host)
	}
	if host := sanitizeHost("example.com:70000"); host != "" {
		t.Errorf("sanitizeHost expected empty for out of range port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r124-prefix/  "); prefix != "/r124-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r124-prefix'", prefix)
	}
	if prefix := sanitizePrefix("//badprefix"); prefix != "" {
		t.Errorf("sanitizePrefix expected empty for double slash, got %q", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ789/qr", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.org")

	urlStr := JoinURL(req, "", "XYZ789")
	want := "https://secure.quiz.org/?room=XYZ789"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR124HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r124QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "")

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
