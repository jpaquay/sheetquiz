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

func r209QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r209-id",
		Title:   "QR R209 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R209?",
				Options:      []string{"X", "Y"},
				CorrectIndex: 0,
				TimeSec:      10,
			},
		},
	}
}

func TestQRR209SanitizationAndJoin(t *testing.T) {
	host := sanitizeHost("secure.example.com:8443")
	if host != "secure.example.com:8443" {
		t.Errorf("sanitizeHost = %q, want secure.example.com:8443", host)
	}

	prefix := sanitizePrefix("/r209-prefix")
	if prefix != "/r209-prefix" {
		t.Errorf("sanitizePrefix = %q, want /r209-prefix", prefix)
	}

	pubBase := sanitizePublicBaseURL("https://secure.example.com/r209")
	if pubBase != "https://secure.example.com/r209" {
		t.Errorf("sanitizePublicBaseURL = %q, want https://secure.example.com/r209", pubBase)
	}

	req := httptest.NewRequest(http.MethodGet, "https://secure.example.com/r209-prefix/api/rooms/ROOM209/qr", nil)
	join := JoinURL(req, "https://secure.example.com/r209", "ROOM209")
	if join != "https://secure.example.com/r209/?room=ROOM209" {
		t.Errorf("JoinURL = %q, want %q", join, "https://secure.example.com/r209/?room=ROOM209")
	}
}

func TestQRR209HandlerConcurrency(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()

	r, err := hub.CreateRoom(r209QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}

	handler := Handler(hub, "/r209-prefix")

	var wg sync.WaitGroup
	workers := 25
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+r.Code+"/qr", nil)
			req.SetPathValue("code", r.Code)
			req.Header.Set("If-None-Match", computeETag("https://localhost/r209-prefix/?room="+r.Code))
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
				t.Errorf("worker %d got status %d", id, rec.Code)
			}
		}(i)
	}
	wg.Wait()
}
