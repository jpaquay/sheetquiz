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

func r128QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r128",
		Title:   "QR R128 Quiz",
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

func TestQRR128SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.example.internal:8080  "); host != "quiz.example.internal:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.example.internal:8080'", host)
	}
	if host := sanitizeHost("example.com:70000"); host != "" {
		t.Errorf("sanitizeHost expected empty for out of range port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r128-sub/path  "); prefix != "/r128-sub/path" {
		t.Errorf("sanitizePrefix = %q, want '/r128-sub/path'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC234/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "quiz.local")

	urlStr := JoinURL(req, "", "ABC234")
	want := "http://quiz.local/?room=ABC234"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR128HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r128QRQuiz())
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
