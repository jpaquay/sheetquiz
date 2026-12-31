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

func TestQREdgesR24JoinURLAndCacheRace(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)

	// Test JoinURL with various headers and sanitization
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "quiz.example.com")
	req.Header.Set("X-Forwarded-Prefix", "/quiz")

	urlStr := JoinURL(req, "", room.Code)
	if urlStr == "" {
		t.Error("expected non-empty JoinURL")
	}

	// Concurrent PNG cache access
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			h := Handler(hub, "https://quiz.example.com")
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
			r.SetPathValue("code", room.Code)
			h.ServeHTTP(rec, r)
		}(i)
	}
	wg.Wait()
}
