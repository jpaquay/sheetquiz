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

func r169QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r169",
		Title:   "QR R169 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R169?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR169SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.edge.local:9090  "); host != "quiz.edge.local:9090" {
		t.Errorf("sanitizeHost = %q, want 'quiz.edge.local:9090'", host)
	}
	if host := sanitizeHost("malformed:port:xyz"); host != "" {
		t.Errorf("sanitizeHost expected empty for malformed port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r169-prefix/  "); prefix != "/r169-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r169-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ987/qr", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.edge")
	req.Header.Set("X-Forwarded-Prefix", "/r169-prefix")

	urlStr := JoinURL(req, "", "XYZ987")
	want := "https://secure.quiz.edge/r169-prefix/?room=XYZ987"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR169HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r169QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r169-prefix")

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
