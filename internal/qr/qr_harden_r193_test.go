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

func r193QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r193-abc",
		Title:   "QR R193 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R193?",
				Options:      []string{"A", "B"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR193SanitizersAndJoinURL(t *testing.T) {
	host := sanitizeHost("example.com:8080")
	if host != "example.com:8080" {
		t.Errorf("sanitizeHost = %q, want example.com:8080", host)
	}

	prefix := sanitizePrefix("/r193-prefix")
	if prefix != "/r193-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r193-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://example.com/r193")
	if pubBase != "https://example.com/r193" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://example.com/r193", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://example.com/r193-prefix/api/rooms/ROOM193/qr", nil)
	join := JoinURL(req, "https://example.com/r193", "ROOM193")
	if join != "https://example.com/r193/?room=ROOM193" {
		t.Errorf("JoinURL = %q, want https://example.com/r193/?room=ROOM193", join)
	}
}

func TestQRR193HandlerConcurrentStress(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r193QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r193-prefix")

	var wg sync.WaitGroup
	workers := 25
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r193-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
