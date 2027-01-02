package qr

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r241QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r241-id",
		Title:   "QR R241 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R241?",
				Options:      []string{"One", "Two"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestQRR241SanitizeAndJoinURLProxyEdges(t *testing.T) {
	// sanitizeHost: comma list, IPv6 literal, port bounds, trailing colon, length limit.
	hostCases := []struct {
		in   string
		want string
	}{
		{"quiz.example.com:8443, other.example.com", "quiz.example.com:8443"},
		{"[2001:db8::1]:8443", "[2001:db8::1]:8443"},
		{"quiz.example.com:0", ""},
		{"quiz.example.com:65536", ""},
		{"quiz.example.com:", ""},
		{"user@quiz.example.com", ""},
		{"quiz.example.com;extra", ""},
		{strings.Repeat("a", 254), ""},
		{strings.Repeat("a", 249) + ".com", strings.Repeat("a", 249) + ".com"},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePrefix: encoded traversal, double slash, trailing slash, invalid UTF-8 pass-through.
	prefixCases := []struct {
		in   string
		want string
	}{
		{"/app/, /other", "/app"},
		{"//evil.example", ""},
		{"/app/../admin", ""},
		{"/app/./sub", ""},
		{"/app/.", ""},
		{"/app%2fsub", ""},
		{"/app%2Esub", ""},
		{"/app%5csub", ""},
		{"/app%00", ""},
		{"/app%0A", ""},
		{"/app%252e", ""},
		{"/" + strings.Repeat("x", 128), ""},
		{"/\xffbad", "/\xffbad"}, // intentionally passed through so Handler fails closed with 400
	}
	for _, tc := range prefixCases {
		if got := sanitizePrefix(tc.in); got != tc.want {
			t.Errorf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL: force query, userinfo, scheme, length cap, encoded dot.
	baseCases := []struct {
		in   string
		want string
	}{
		{"https://quiz.example.com/sub/", "https://quiz.example.com/sub"},
		{"https://quiz.example.com?", ""},
		{"https://user:pass@quiz.example.com", ""},
		{"ftp://quiz.example.com", ""},
		{"https://quiz.example.com/a;b", ""},
		{"https://quiz.example.com/%2e%2e", ""},
		{"https://quiz.example.com/" + strings.Repeat("p", maxPublicBaseURLLen), ""},
	}
	for _, tc := range baseCases {
		if got := sanitizePublicBaseURL(tc.in); got != tc.want {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// JoinURL with nil request and empty publicBaseURL defaults to http://localhost.
	if got := JoinURL(nil, "", "  ab23cd "); got != "http://localhost/?room=AB23CD" {
		t.Errorf("JoinURL(nil) = %q", got)
	}

	// Trusted loopback proxy honors X-Forwarded-* headers (first comma entry).
	trustedReq := httptest.NewRequest(http.MethodGet, "http://internal.example.com/api/rooms/AB23CD/qr", nil)
	trustedReq.RemoteAddr = "127.0.0.1:45678"
	trustedReq.Header.Set("X-Forwarded-Proto", "https, http")
	trustedReq.Header.Set("X-Forwarded-Host", "play.example.com, internal.example.com")
	trustedReq.Header.Set("X-Forwarded-Prefix", "/quiz/, /ignored")
	if got := JoinURL(trustedReq, "", "AB23CD"); got != "https://play.example.com/quiz/?room=AB23CD" {
		t.Errorf("trusted proxy JoinURL = %q", got)
	}

	// Untrusted public peer (RFC 5737 TEST-NET-3) cannot spoof X-Forwarded-* headers.
	untrustedReq := httptest.NewRequest(http.MethodGet, "http://direct.example.com/api/rooms/AB23CD/qr", nil)
	untrustedReq.RemoteAddr = "203.0.113.42:54321"
	untrustedReq.Header.Set("X-Forwarded-Proto", "https")
	untrustedReq.Header.Set("X-Forwarded-Host", "spoof.example.com")
	untrustedReq.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(untrustedReq, "", "AB23CD"); got != "http://direct.example.com/?room=AB23CD" {
		t.Errorf("untrusted peer JoinURL = %q", got)
	}
}

func TestQRR241IfNoneMatchAndLRUCacheByteEviction(t *testing.T) {
	etag := `"abcdef0123456789abcdef0123456789"`
	if !ifNoneMatchMatches("*", etag) {
		t.Error("wildcard * should match non-empty etag")
	}
	if ifNoneMatchMatches("*", "") {
		t.Error("wildcard * should not match empty etag")
	}
	if !ifNoneMatchMatches(`"other", W/`+etag, etag) {
		t.Error("weak ETag should match")
	}
	if ifNoneMatchMatches(strings.Repeat(`"x",`, 1200)+etag, etag) {
		t.Error("oversized If-None-Match header must return false")
	}

	// Exactly maxIfNoneMatchTags (32) tags: 32nd matches, 33rd does not.
	var tags32 []string
	for i := 0; i < maxIfNoneMatchTags-1; i++ {
		tags32 = append(tags32, fmt.Sprintf(`"t%d"`, i))
	}
	header32 := strings.Join(append(append([]string(nil), tags32...), etag), ", ")
	if !ifNoneMatchMatches(header32, etag) {
		t.Error("expected 32nd tag to match")
	}
	header33 := strings.Join(append(append(append([]string(nil), tags32...), `"extra"`), etag), ", ")
	if ifNoneMatchMatches(header33, etag) {
		t.Error("expected 33rd tag beyond limit to be ignored")
	}

	// LRU cache byte eviction and overwrite growth.
	defaultCache := newPNGLRUCacheWithByteLimit(0, 0)
	if defaultCache.maxSize != maxQRCacheEntries || defaultCache.maxBytes != maxQRCacheBytes {
		t.Errorf("unexpected default cache limits: size=%d bytes=%d", defaultCache.maxSize, defaultCache.maxBytes)
	}

	c := newPNGLRUCacheWithByteLimit(4, 10)
	c.put("empty", nil)
	c.put("huge", make([]byte, 11))
	if _, ok := c.get("empty"); ok {
		t.Error("empty value should not be cached")
	}
	if _, ok := c.get("huge"); ok {
		t.Error("oversized value should not be cached")
	}
	c.put("k1", []byte("1111")) // 4 bytes
	c.put("k2", []byte("2222")) // 8 bytes
	_, _ = c.get("k1")          // k1 becomes MRU; k2 is LRU
	c.put("k1", []byte("1111111"))
	// Overwriting k1 to 7 bytes makes total 11 > 10, so LRU k2 must be evicted.
	if _, ok := c.get("k2"); ok {
		t.Error("expected LRU key k2 evicted after k1 grew")
	}
	if got, ok := c.get("k1"); !ok || string(got) != "1111111" {
		t.Errorf("k1 get failed: ok=%v got=%q", ok, string(got))
	}
	if c.curBytes != 7 {
		t.Errorf("curBytes = %d, want 7", c.curBytes)
	}
}

func TestQRR241HandlerStatusPathsAndCanceledMiss(t *testing.T) {
	// nil hub -> 503.
	nilHandler := Handler(nil, "https://quiz.example.com")
	req := httptest.NewRequest(http.MethodGet, "/api/rooms/AB23CD/qr", nil)
	req.SetPathValue("code", "AB23CD")
	rec := httptest.NewRecorder()
	nilHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil hub status = %d, want 503", rec.Code)
	}

	hub := game.NewHub(time.Minute, time.Second)
	defer hub.Close()
	room, err := hub.CreateRoom(r241QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom failed: %v", err)
	}
	h := Handler(hub, "")

	// Non-GET/HEAD -> 405 with Allow header.
	postReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/qr", nil)
	postReq.SetPathValue("code", room.Code)
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST status=%d Allow=%q, want 405 GET, HEAD", postRec.Code, postRec.Header().Get("Allow"))
	}

	// Empty and oversized room codes -> 404.
	for _, code := range []string{"", strings.Repeat("A", maxQRRoomCodeLen+1), "ZZZZZZ"} {
		badReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		badReq.SetPathValue("code", code)
		badRec := httptest.NewRecorder()
		h.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusNotFound {
			t.Errorf("code=%q status=%d, want 404", code, badRec.Code)
		}
	}

	// Invalid UTF-8 in X-Forwarded-Prefix from trusted proxy must fail closed with 400.
	utfReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	utfReq.RemoteAddr = "127.0.0.1:40000"
	utfReq.SetPathValue("code", room.Code)
	utfReq.Header.Set("X-Forwarded-Prefix", "/\xffbad")
	utfRec := httptest.NewRecorder()
	h.ServeHTTP(utfRec, utfReq)
	if utfRec.Code != http.StatusBadRequest {
		t.Errorf("invalid UTF-8 prefix status = %d, want 400", utfRec.Code)
	}

	// Oversized public base URL joined payload (>512 bytes) -> 400.
	longBase := "https://quiz.example.com/" + strings.Repeat("a", maxPublicBaseURLLen-30)
	longH := Handler(hub, longBase)
	longReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	longReq.SetPathValue("code", room.Code)
	longRec := httptest.NewRecorder()
	longH.ServeHTTP(longRec, longReq)
	if longRec.Code != http.StatusBadRequest {
		t.Errorf("oversized QR payload status = %d, want 400", longRec.Code)
	}

	// Canceled request context on cache miss returns empty body without crashing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/"+room.Code+"/qr", nil).WithContext(ctx)
	canceledReq.RemoteAddr = "127.0.0.1:40001"
	canceledReq.SetPathValue("code", room.Code)
	canceledRec := httptest.NewRecorder()
	h.ServeHTTP(canceledRec, canceledReq)
	if canceledRec.Body.Len() != 0 {
		t.Errorf("expected empty body on canceled cache miss, got %d bytes", canceledRec.Body.Len())
	}

	// HEAD returns 200 image/png with empty body and security headers.
	headReq := httptest.NewRequest(http.MethodHead, "http://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	headReq.RemoteAddr = "127.0.0.1:40002"
	headReq.SetPathValue("code", room.Code)
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Errorf("HEAD status=%d bodyLen=%d, want 200 empty", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("Content-Type") != "image/png" || headRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("unexpected HEAD headers: %v", headRec.Header())
	}
	etag := headRec.Header().Get("ETag")

	// Live GET produces valid PNG signature matching ETag.
	getReq := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	getReq.RemoteAddr = "127.0.0.1:40003"
	getReq.SetPathValue("code", room.Code)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !bytes.HasPrefix(getRec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Errorf("GET status=%d invalid PNG header", getRec.Code)
	}

	// HEAD with matching weak If-None-Match -> 304.
	notModReq := httptest.NewRequest(http.MethodHead, "http://quiz.example.com/api/rooms/"+room.Code+"/qr", nil)
	notModReq.RemoteAddr = "127.0.0.1:40004"
	notModReq.SetPathValue("code", room.Code)
	notModReq.Header.Set("If-None-Match", "W/"+etag)
	notModRec := httptest.NewRecorder()
	h.ServeHTTP(notModRec, notModReq)
	if notModRec.Code != http.StatusNotModified {
		t.Errorf("HEAD weak If-None-Match status = %d, want 304", notModRec.Code)
	}
}

func TestQRR241CacheAndHandlerRaceStress(t *testing.T) {
	cache := newPNGLRUCacheWithByteLimit(8, 128)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				key := fmt.Sprintf("r241-k-%d", (id+j)%10)
				cache.put(key, []byte(fmt.Sprintf("png-%02d-%02d", id, j)))
				_, _ = cache.get(key)
				_ = sanitizeHost("quiz.example.com:8443")
				_ = sanitizePrefix("/r241")
				_ = ifNoneMatchMatches(`W/"0000"`, `"0000"`)
			}
		}(i)
	}
	wg.Wait()
}
