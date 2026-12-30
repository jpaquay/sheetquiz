package qr

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestJoinURLSanitizesForwardedHeaders(t *testing.T) {
	// Malicious X-Forwarded-Proto, X-Forwarded-Host, and X-Forwarded-Prefix must be ignored.
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/ABC123/qr", nil)
	req.Host = "quiz.example.com"
	req.Header.Set("X-Forwarded-Proto", "javascript")
	req.Header.Set("X-Forwarded-Host", "evil.com@quiz.example.com/phish")
	req.Header.Set("X-Forwarded-Prefix", "//evil.com/../../pwn")

	got := JoinURL(req, "", "ABC123")
	if got != "https://quiz.example.com/?room=ABC123" {
		t.Fatalf("JoinURL did not sanitize injected headers: %q", got)
	}

	// Malicious Host header without X-Forwarded-Host must fall back to localhost.
	badHostReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/rooms/ABC123/qr", nil)
	badHostReq.Host = "evil.com/phish?x=1"
	badHostReq.Header.Set("X-Forwarded-Proto", "data:text/html")
	badHostReq.Header.Set("X-Forwarded-Prefix", "/quiz/%2e%2e/admin")
	if got := JoinURL(badHostReq, "", "abc123"); got != "http://localhost/?room=ABC123" {
		t.Fatalf("JoinURL malicious Host fallback = %q, want http://localhost/?room=ABC123", got)
	}

	// Valid reverse-proxy headers are preserved cleanly when coming from a trusted proxy hop.
	reqOK := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/rooms/XYZ999/qr", nil)
	reqOK.RemoteAddr = "127.0.0.1:8080"
	reqOK.Host = "127.0.0.1:8080"
	reqOK.Header.Set("X-Forwarded-Proto", "https, http")
	reqOK.Header.Set("X-Forwarded-Host", "play.example.com, internal.local")
	reqOK.Header.Set("X-Forwarded-Prefix", "/quiz/, /other")

	gotOK := JoinURL(reqOK, "", "XYZ999")
	if gotOK != "https://play.example.com/quiz/?room=XYZ999" {
		t.Fatalf("JoinURL valid proxy headers = %q, want https://play.example.com/quiz/?room=XYZ999", gotOK)
	}
}

func TestJoinURLIgnoresForwardedHeadersFromUntrustedRemoteAddr(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/XYZ999/qr", nil)
	req.RemoteAddr = "198.51.100.44:5555"
	req.Host = "quiz.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "attacker.invalid")
	req.Header.Set("X-Forwarded-Prefix", "/phish")

	got := JoinURL(req, "", "XYZ999")
	if got != "http://quiz.example.com/?room=XYZ999" {
		t.Fatalf("JoinURL trusted spoofed headers from public peer: got %q", got)
	}
}

func TestJoinURLPublicBaseURLOverridesHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://internal:8080/api/rooms/ROOM42/qr", nil)
	req.Host = "internal:8080"
	req.Header.Set("X-Forwarded-Proto", "http")
	req.Header.Set("X-Forwarded-Host", "spoofed.example.com")
	req.Header.Set("X-Forwarded-Prefix", "/evil")

	got := JoinURL(req, "https://public.sheetquiz.app/ ", "room42")
	if got != "https://public.sheetquiz.app/?room=ROOM42" {
		t.Fatalf("JoinURL with PUBLIC_BASE_URL = %q, want https://public.sheetquiz.app/?room=ROOM42", got)
	}
	// Invalid or oversized publicBaseURL must be ignored cleanly.
	for _, bad := range []string{
		"javascript:alert(1)",
		"https://user:pass@quiz.example.com",
		"https://quiz.example.com?foo=bar",
		"https://quiz.example.com/" + strings.Repeat("a", maxPublicBaseURLLen),
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Fatalf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}
}

func TestHandlerRejectsOversizedPayloadAndRoomCode(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Valid publicBaseURL that pushes final JoinURL past maxQRPayloadBytes must return 400 without caching.
	longBase := "https://quiz.example.com/" + strings.Repeat("p", maxQRPayloadBytes-len("https://quiz.example.com/"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, longBase))

	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized QR payload status = %d, want 400", rec.Code)
	}

	// Oversized room code returns 404.
	longCodeReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+strings.Repeat("A", maxQRRoomCodeLen+1)+"/qr", nil)
	longCodeRec := httptest.NewRecorder()
	mux.ServeHTTP(longCodeRec, longCodeReq)
	if longCodeRec.Code != http.StatusNotFound {
		t.Fatalf("oversized room code status = %d, want 404", longCodeRec.Code)
	}
}

func TestJoinURLForwardedPrefixCases(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		want   string
	}{
		{name: "root slash", prefix: "/", want: "https://quiz.example.com/?room=R1"},
		{name: "single segment", prefix: "/quiz", want: "https://quiz.example.com/quiz/?room=R1"},
		{name: "nested trailing slash", prefix: "/app/quiz/", want: "https://quiz.example.com/app/quiz/?room=R1"},
		{name: "no leading slash rejected", prefix: "quiz", want: "https://quiz.example.com/?room=R1"},
		{name: "double slash rejected", prefix: "//evil.com", want: "https://quiz.example.com/?room=R1"},
		{name: "dotdot rejected", prefix: "/quiz/../admin", want: "https://quiz.example.com/?room=R1"},
		{name: "query char rejected", prefix: "/quiz?a=b", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded dot lower rejected", prefix: "/quiz/%2e%2e/admin", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded dot upper rejected", prefix: "/quiz/%2E%2E/admin", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded slash lower rejected", prefix: "/quiz/%2fadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded slash upper rejected", prefix: "/quiz/%2Fadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded backslash lower rejected", prefix: "/quiz/%5cadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "encoded backslash upper rejected", prefix: "/quiz/%5Cadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded dot lower rejected", prefix: "/quiz/%252e%252e/admin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded dot mixed rejected", prefix: "/quiz/%252E/admin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded slash lower rejected", prefix: "/quiz/%252fadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded slash upper rejected", prefix: "/quiz/%252Fadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded backslash lower rejected", prefix: "/quiz/%255cadmin", want: "https://quiz.example.com/?room=R1"},
		{name: "double-encoded backslash upper rejected", prefix: "/quiz/%255Cadmin", want: "https://quiz.example.com/?room=R1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/R1/qr", nil)
			req.RemoteAddr = "127.0.0.1:8080"
			req.Host = "quiz.example.com"
			req.Header.Set("X-Forwarded-Prefix", tc.prefix)
			if got := JoinURL(req, "", "R1"); got != tc.want {
				t.Fatalf("JoinURL(prefix=%q) = %q, want %q", tc.prefix, got, tc.want)
			}
		})
	}
}

func TestHandlerPNG404AndETagCaching(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, ""))

	// 1. Unknown room -> 404.
	notFoundReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/NOPE99/qr", nil)
	notFoundRec := httptest.NewRecorder()
	mux.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusNotFound {
		t.Fatalf("unknown room status = %d, want 404", notFoundRec.Code)
	}

	// 2. Existing room -> 200 OK with PNG magic bytes, ETag, Cache-Control, and Vary.
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	req.Host = "quiz.example.com"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("valid room status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", ct)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if !bytes.HasPrefix(rec.Body.Bytes(), pngMagic) {
		t.Fatalf("response body does not start with PNG magic bytes")
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) || !strings.HasSuffix(etag, `"`) {
		t.Fatalf("unexpected ETag header: %q", etag)
	}
	if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "X-Forwarded-Prefix") {
		t.Fatalf("Vary header missing X-Forwarded-Prefix: %q", vary)
	}

	// 3. Matching If-None-Match -> 304 Not Modified with empty body.
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		condReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
		condReq.Host = "quiz.example.com"
		condReq.Header.Set("If-None-Match", inm)
		condRec := httptest.NewRecorder()
		mux.ServeHTTP(condRec, condReq)
		if condRec.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q status = %d, want 304", inm, condRec.Code)
		}
		if condRec.Body.Len() != 0 {
			t.Fatalf("If-None-Match=%q body len = %d, want 0", inm, condRec.Body.Len())
		}
		if condRec.Header().Get("ETag") != etag {
			t.Fatalf("304 ETag = %q, want %q", condRec.Header().Get("ETag"), etag)
		}
	}

	// 4. Different X-Forwarded-Prefix from trusted proxy yields a different ETag and returns 200 OK even with old If-None-Match.
	prefReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	prefReq.RemoteAddr = "127.0.0.1:8080"
	prefReq.Host = "quiz.example.com"
	prefReq.Header.Set("X-Forwarded-Prefix", "/sub")
	prefReq.Header.Set("If-None-Match", etag)
	prefRec := httptest.NewRecorder()
	mux.ServeHTTP(prefRec, prefReq)
	if prefRec.Code != http.StatusOK {
		t.Fatalf("changed prefix with old ETag status = %d, want 200", prefRec.Code)
	}
	if prefRec.Header().Get("ETag") == etag {
		t.Fatalf("expected different ETag when X-Forwarded-Prefix changes")
	}
}

func TestHandlerCapsOversizedForwardedHeadersAndSupportsHEAD(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/qr", Handler(hub, ""))

	// Oversized X-Forwarded-Prefix / X-Forwarded-Host must be ignored cleanly rather than failing QR v40 capacity (500).
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	req.Host = "quiz.example.com"
	req.Header.Set("X-Forwarded-Prefix", "/"+strings.Repeat("a", 3000))
	req.Header.Set("X-Forwarded-Host", strings.Repeat("b", 300)+".example.com")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("oversized proxy header QR status = %d, want 200", rec.Code)
	}

	// HEAD returns 200 with ETag and empty body.
	headReq := httptest.NewRequest(http.MethodHead, "https://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	headReq.Host = "quiz.example.com"
	headRec := httptest.NewRecorder()
	mux.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("ETag") == "" {
		t.Fatalf("HEAD /qr unexpected: code=%d len=%d etag=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("ETag"))
	}
}

func TestHandlerQRCacheHitAndLRUEviction(t *testing.T) {
	c := newPNGLRUCache(2)
	c.put("k1", []byte{1})
	c.put("k2", []byte{2})
	if _, ok := c.get("k1"); !ok {
		t.Fatal("expected k1 in cache")
	}
	c.put("k3", []byte{3}) // evicts k2 (LRU)
	if _, ok := c.get("k2"); ok {
		t.Fatal("expected k2 to be evicted")
	}
	if _, ok := c.get("k1"); !ok {
		t.Fatal("expected k1 to stay warm after get()")
	}
}

func BenchmarkHandlerQR(b *testing.B) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		b.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.netdev.be")
	req := httptest.NewRequest(http.MethodGet, "https://quiz.netdev.be/api/rooms/"+room.Code+"/qr", nil)
	req.SetPathValue("code", room.Code)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func TestHandlerDirectMethodGuard(t *testing.T) {
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://quiz.example.com")

	cases := []struct {
		name      string
		method    string
		code      string
		wantCode  int
		wantAllow string
	}{
		{name: "POST existing room rejected before lookup", method: http.MethodPost, code: room.Code, wantCode: http.StatusMethodNotAllowed, wantAllow: "GET, HEAD"},
		{name: "DELETE existing room rejected before lookup", method: http.MethodDelete, code: room.Code, wantCode: http.StatusMethodNotAllowed, wantAllow: "GET, HEAD"},
		{name: "POST missing room still returns 405", method: http.MethodPost, code: "NOPE99", wantCode: http.StatusMethodNotAllowed, wantAllow: "GET, HEAD"},
		{name: "DELETE empty code still returns 405", method: http.MethodDelete, code: "", wantCode: http.StatusMethodNotAllowed, wantAllow: "GET, HEAD"},
		{name: "GET existing room succeeds", method: http.MethodGet, code: room.Code, wantCode: http.StatusOK},
		{name: "HEAD existing room succeeds", method: http.MethodHead, code: room.Code, wantCode: http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "https://quiz.example.com/api/rooms/"+tc.code+"/qr", nil)
			if tc.code != "" {
				req.SetPathValue("code", tc.code)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s code=%q status = %d, want %d", tc.method, tc.code, rec.Code, tc.wantCode)
			}
			if tc.wantAllow != "" {
				if got := rec.Header().Get("Allow"); got != tc.wantAllow {
					t.Fatalf("%s Allow header = %q, want %q", tc.method, got, tc.wantAllow)
				}
			}
			if tc.method == http.MethodHead && rec.Body.Len() != 0 {
				t.Fatalf("HEAD body len = %d, want 0", rec.Body.Len())
			}
			if tc.method == http.MethodGet && rec.Header().Get("Content-Type") != "image/png" {
				t.Fatalf("GET Content-Type = %q, want image/png", rec.Header().Get("Content-Type"))
			}
		})
	}
}
