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

func r144QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r144",
		Title:   "QR R144 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R144?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR144SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  quiz.internal.domain:443  "); host != "quiz.internal.domain:443" {
		t.Errorf("sanitizeHost = %q, want 'quiz.internal.domain:443'", host)
	}
	if host := sanitizeHost("invalid-host:99999"); host != "" {
		t.Errorf("sanitizeHost expected empty for out-of-range port, got %q", host)
	}

	if prefix := sanitizePrefix("  /r144-prefix/  "); prefix != "/r144-prefix" {
		t.Errorf("sanitizePrefix = %q, want '/r144-prefix'", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC234/qr", nil)
	req.RemoteAddr = "127.0.0.1:5432"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "secure.quiz.internal")
	req.Header.Set("X-Forwarded-Prefix", "/r144-prefix")

	urlStr := JoinURL(req, "", "ABC234")
	want := "https://secure.quiz.internal/r144-prefix/?room=ABC234"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR144HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r144QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r144-prefix")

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
