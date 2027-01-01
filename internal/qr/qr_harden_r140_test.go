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

func r140QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r140",
		Title:   "QR R140 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R140?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR140SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.external.domain:443  "); host != "quiz.external.domain:443" {
		t.Errorf("sanitizeHost = %q, want 'quiz.external.domain:443'", host)
	}
	if host := sanitizeHost("invalid-host:-1"); host != "" {
		t.Errorf("sanitizeHost expected empty for negative port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r140-prefix/  "); prefix != "/r140-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r140-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ789/qr", nil)
	req.RemoteAddr = "127.0.0.1:5432"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.external")
	req.Header.Set("X-Forwarded-Prefix", "/r140-prefix")

	urlStr := JoinURL(req, "", "XYZ789")
	want := "https://secure.quiz.external/r140-prefix/?room=XYZ789"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR140HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r140QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r140-prefix")

	var wg sync.WaitGroup
	workers := 25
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
