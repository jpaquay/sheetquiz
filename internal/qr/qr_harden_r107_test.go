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

func r107QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r107",
		Title:   "QR R107 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question 1?",
				Options:      []string{"ChoiceA", "ChoiceB"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR107JoinURLAndProxyHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/rooms/ABC123/qr", nil)
	req.RemoteAddr = "192.168.1.1:1234"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "quiz.example.com")
	req.Header.Set("X-Forwarded-Prefix", "/custom-prefix")

	urlStr := JoinURL(req, "", "abc123")
	want := "https://quiz.example.com/custom-prefix/?room=ABC123"
	if urlStr != want {
		t.Errorf("JoinURL = %q, want %q", urlStr, want)
	}

	if sanitizePublicBaseURL("ftp://example.com") != "" {
		t.Error("expected ftp scheme to be rejected")
	}
	if sanitizePublicBaseURL("https://example.com/path#fragment") != "" {
		t.Error("expected base URL with fragment to be rejected")
	}
}

func TestQRR107IfNoneMatchMatchesEdges(t *testing.T) {
	etag := `"abcde1234567890"`

	if !ifNoneMatchMatches(`"abcde1234567890"`, etag) {
		t.Error("expected direct etag match")
	}
	if !ifNoneMatchMatches(`W/"abcde1234567890"`, etag) {
		t.Error("expected weak etag match")
	}
	if !ifNoneMatchMatches(`*`, etag) {
		t.Error("expected wildcard match")
	}
	if ifNoneMatchMatches(`"other"`, etag) {
		t.Error("expected non-matching etag to fail")
	}
	if ifNoneMatchMatches("", etag) {
		t.Error("expected empty header to fail")
	}
}

func TestQRR107HandlerConcurrentRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r107QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "")

	var wg sync.WaitGroup
	workers := 10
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
