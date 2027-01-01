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

func r152QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r152",
		Title:   "QR R152 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R152?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR152SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.internal.cluster:9000  "); host != "quiz.internal.cluster:9000" {
		t.Errorf("sanitizeHost = %q, want 'quiz.internal.cluster:9000'", host)
	}
	if host := sanitizeHost("invalid:99999"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r152-prefix/  "); prefix != "/r152-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r152-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ888/qr", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.internal")
	req.Header.Set("X-Forwarded-Prefix", "/r152-prefix")

	urlStr := JoinURL(req, "", "XYZ888")
	want := "https://secure.quiz.internal/r152-prefix/?room=XYZ888"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR152HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r152QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r152-prefix")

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
