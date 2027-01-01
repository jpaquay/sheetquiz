package qr

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestQRHardenR69UnicodeControlsAndEmptyQueryFragment(t *testing.T) {
	hostCases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_host", "quiz.example.com", "quiz.example.com"},
		{"valid_host_port", "quiz.example.com:8443", "quiz.example.com:8443"},
		{"c1_nel_embedded", "quiz\u0085.example.com", ""},
		{"zwsp", "quiz.example.com\u200b", ""},
		{"bidi_rlo", "\u202equiz.example.com", ""},
		{"bidi_isolate", "quiz\u2066.example.com\u2069", ""},
		{"bom", "\ufeffquiz.example.com", ""},
		{"line_sep_embedded", "quiz\u2028.example.com", ""},
		{"para_sep_embedded", "quiz\u2029.example.com", ""},
		{"invalid_utf8", "quiz.example.com\xff", ""},
	}
	for _, tc := range hostCases {
		t.Run("host_"+tc.name, func(t *testing.T) {
			if got := sanitizeHost(tc.in); got != tc.want {
				t.Fatalf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	prefixCases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_prefix", "/app/quiz/", "/app/quiz"},
		{"invalid_utf8_passthrough_for_handler_400", "/app/\xffquiz", "/app/\xffquiz"},
		{"c1_control", "/app/\u0085quiz", ""},
		{"zwsp", "/app/\u200bquiz", ""},
		{"bidi_rlo", "/app/\u202equiz", ""},
		{"line_sep", "/app/\u2028quiz", ""},
		{"para_sep", "/app/\u2029quiz", ""},
		{"bom", "/\ufeffapp", ""},
	}
	for _, tc := range prefixCases {
		t.Run("prefix_"+tc.name, func(t *testing.T) {
			if got := sanitizePrefix(tc.in); got != tc.want {
				t.Fatalf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	baseCases := []struct {
		name string
		in   string
		want string
	}{
		{"valid_base", "https://quiz.example.com/app/", "https://quiz.example.com/app"},
		{"empty_query", "https://quiz.example.com?", ""},
		{"empty_query_with_path", "https://quiz.example.com/app?", ""},
		{"empty_fragment", "https://quiz.example.com#", ""},
		{"empty_fragment_with_path", "https://quiz.example.com/app#", ""},
		{"c1_control_path_embedded", "https://quiz.example.com/a\u0085b", ""},
		{"zwsp_path", "https://quiz.example.com/app\u200b", ""},
		{"bidi_host", "https://\u202equiz.example.com/app", ""},
		{"line_sep_path_embedded", "https://quiz.example.com/a\u2028b", ""},
		{"para_sep_path_embedded", "https://quiz.example.com/a\u2029b", ""},
		{"invalid_utf8_path", "https://quiz.example.com/app\xff", ""},
	}
	for _, tc := range baseCases {
		t.Run("base_"+tc.name, func(t *testing.T) {
			if got := sanitizePublicBaseURL(tc.in); got != tc.want {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// JoinURL must fall back safely when base URL has trailing ? or # or prefix has bidi/control chars.
	req := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/ABCD/qr", nil)
	req.Host = "quiz.example.com"
	req.RemoteAddr = ""
	req.Header.Set("X-Forwarded-Prefix", "/bad\u202eprefix")
	if got := JoinURL(req, "https://quiz.example.com#", "abcd"); got != "http://quiz.example.com/?room=ABCD" {
		t.Fatalf("JoinURL with empty-fragment base and bidi prefix = %q", got)
	}
	if got := JoinURL(req, "https://quiz.example.com?", "abcd"); got != "http://quiz.example.com/?room=ABCD" {
		t.Fatalf("JoinURL with empty-query base and bidi prefix = %q", got)
	}

	// Race stress on sanitizers and JoinURL.
	var wg sync.WaitGroup
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = hasUnsafeURLControl("https://quiz.example.com/\u202e\xff")
			_ = sanitizeHost("quiz.example.com\u200b")
			_ = sanitizePrefix("/app/\xff")
			_ = sanitizePublicBaseURL("https://quiz.example.com?")
			_ = JoinURL(req, "https://quiz.example.com#", "abcd")
		}()
	}
	wg.Wait()
}
