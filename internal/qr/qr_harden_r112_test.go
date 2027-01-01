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

func r112QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r112",
		Title:   "QR R112 Quiz",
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

func TestQRR112SanitizationAndJoinURLEdges(t *testing.T) {
	if host := sanitizeHost("  example.com:8080  "); host != "example.com:8080" {
		t.Errorf("sanitizeHost = %q, want 'example.com:8080'", host)
	}
	if host := sanitizeHost("invalid host with spaces"); host != "" {
		t.Errorf("sanitizeHost expected empty for invalid host, got %q", host)
	}

	if prefix := sanitizePrefix("  /sub/path/  "); prefix != "/sub/path" {
		t.Errorf("sanitizePrefix = %q, want '/sub/path'", prefix)
	}
	if prefix := sanitizePrefix("invalid-prefix"); prefix != "" {
		t.Errorf("sanitizePrefix expected empty for invalid prefix, got %q", prefix)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/XYZ987/qr", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "quiz.test.org")
	req.Header.Set("X-Forwarded-Prefix", "/quiz-prefix")

	urlStr := JoinURL(req, "", "XYZ987")
	want := "https://quiz.test.org/quiz-prefix/?room=XYZ987"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}
}

func TestQRR112IfNoneMatchEdges(t *testing.T) {
	etag := `"tag1234567890"`

	if !ifNoneMatchMatches(`"tag1234567890"`, etag) {
		t.Error("expected exact etag match")
	}
	if !ifNoneMatchMatches(`W/"tag1234567890"`, etag) {
		t.Error("expected weak etag match")
	}
	if !ifNoneMatchMatches(`*`, etag) {
		t.Error("expected wildcard match")
	}
	if ifNoneMatchMatches(`"wrong"`, etag) {
		t.Error("expected mismatching etag to return false")
	}
}

func TestQRR112HandlerConcurrentLoad(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r112QRQuiz())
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
