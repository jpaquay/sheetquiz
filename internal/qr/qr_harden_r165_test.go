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

func r165QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r165",
		Title:   "QR R165 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R165?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR165SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.cluster.local:8080  "); host != "quiz.cluster.local:8080" {
		t.Errorf("sanitizeHost = %q, want 'quiz.cluster.local:8080'", host)
	}
	if host := sanitizeHost("invalid:port"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r165-prefix/  "); prefix != "/r165-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r165-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC123/qr", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.cluster")
	req.Header.Set("X-Forwarded-Prefix", "/r165-prefix")

	urlStr := JoinURL(req, "", "ABC123")
	want := "https://secure.quiz.cluster/r165-prefix/?room=ABC123"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR165HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r165QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r165-prefix")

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
