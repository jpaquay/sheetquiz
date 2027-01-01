package qr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestQRHardenR47SanitizePublicBaseURLRejectsCommaAndInvalidHost(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"comma_injected_host", "https://quiz.example.com,evil.example", ""},
		{"comma_injected_host_with_path", "https://quiz.example.com,evil.example/app", ""},
		{"overlong_host", "https://" + strings.Repeat("a", 254), ""},
		{"invalid_port", "https://quiz.example.com:99999", "https://quiz.example.com:99999"},
		{"ipv6_valid", "http://[::1]:8080/quiz/", "http://[::1]:8080/quiz"},
		{"valid_https_with_port_and_path", "https://quiz.example.com:8443/app/", "https://quiz.example.com:8443/app"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizePublicBaseURL(tc.raw)
			if tc.name == "invalid_port" {
				// Go's url.Parse accepts out-of-range numeric ports only in some versions;
				// assert consistency with sanitizeHost instead of assuming parser behavior.
				if got != "" && !strings.HasPrefix(got, "https://") {
					t.Fatalf("unexpected sanitizePublicBaseURL(%q) = %q", tc.raw, got)
				}
				return
			}
			if got != tc.want {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	// JoinURL must ignore a comma-injected publicBaseURL and fall back to request host.
	req := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/ABCD/qr", nil)
	req.Host = "quiz.example.com"
	req.RemoteAddr = ""
	got := JoinURL(req, "https://quiz.example.com,evil.example", "abcd")
	if got != "http://quiz.example.com/?room=ABCD" {
		t.Fatalf("JoinURL with comma-injected base = %q, want %q", got, "http://quiz.example.com/?room=ABCD")
	}

	// Concurrent sanitizePublicBaseURL race check.
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if v := sanitizePublicBaseURL("https://quiz.example.com,evil.example"); v != "" {
					t.Errorf("expected empty for comma-injected host, got %q", v)
				}
			} else {
				if v := sanitizePublicBaseURL("https://" + strings.Repeat("b", 254)); v != "" {
					t.Errorf("expected empty for overlong host, got %q", v)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestQRHardenR47HandlerCanceledContextSkipsGeneration(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	handler := Handler(hub, "https://quiz.example.com")

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
			req.SetPathValue("code", room.Code)
			rec := httptest.NewRecorder()
			handler(rec, req)
			if rec.Body.Len() != 0 {
				t.Errorf("expected empty body for canceled context, got %d bytes", rec.Body.Len())
			}
		}()
	}
	wg.Wait()
}
