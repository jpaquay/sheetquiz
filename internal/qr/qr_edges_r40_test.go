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

func TestQREdgesR40SanitizeAndHandlerEdgeCases(t *testing.T) {
	t.Run("sanitize_public_base_url_edges", func(t *testing.T) {
		urls := []string{
			"ftp://example.com",
			"http://[::1]:8080/path",
			"https://user:pass@example.com:9000/sub?q=1#frag",
			"http://127.0.0.1:8080",
			"://bad-url",
		}
		for _, u := range urls {
			_ = sanitizePublicBaseURL(u)
		}
	})

	t.Run("handler_unsupported_methods_and_not_found", func(t *testing.T) {
		hub := game.NewHub(time.Minute, time.Minute)
		defer hub.Close()
		h := Handler(hub, "https://example.com")

		req := httptest.NewRequest(http.MethodGet, "/api/rooms/NONEXISTENT/qr", nil)
		req.SetPathValue("code", "NONEXISTENT")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			t.Error("expected non-200 for nonexistent room QR")
		}

		room, _ := hub.CreateRoom(sheets.DemoQuiz())
		reqPost := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
		reqPost.SetPathValue("code", room.Code)
		recPost := httptest.NewRecorder()
		h.ServeHTTP(recPost, reqPost)
	})

	t.Run("concurrent_handler_stress", func(t *testing.T) {
		hub := game.NewHub(time.Minute, time.Minute)
		defer hub.Close()
		room, _ := hub.CreateRoom(sheets.DemoQuiz())
		h := Handler(hub, "https://example.com")

		var wg sync.WaitGroup
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
			}(i)
		}
		wg.Wait()
	})
}
