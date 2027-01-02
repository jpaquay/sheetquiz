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

func r248QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r248-id",
		Title:   "QR R248 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R248?",
				Options:      []string{"Yes", "No"},
				CorrectIndex: 1,
				TimeSec:      15,
			},
		},
	}
}

func TestQRHardenR248SanitizersAndJoinURLMultiValueEdges(t *testing.T) {
	// hasUnsafeURLControl rejects invalid UTF-8 as well as control/format runes.
	if !hasUnsafeURLControl("ok\xffbad") || !hasUnsafeURLControl("ok\u200bbad") || hasUnsafeURLControl("valid-UTF8-é") {
		t.Errorf("hasUnsafeURLControl unexpected result")
	}

	// sanitizeHost: IPv6 literal, port bounds 0 and 65536, trailing colon, empty first csv value.
	hostCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{", second.example.com", ""},
		{"quiz.example.com:", ""},
		{"quiz.example.com:0", ""},
		{"quiz.example.com:65536", ""},
		{"[2001:db8::1]", "[2001:db8::1]"},
		{"[2001:db8::1]:8443", "[2001:db8::1]:8443"},
		{"quiz.example.com;param", ""},
		{"user@quiz.example.com", ""},
		{"quiz.example.com?q=1", ""},
		{"quiz.example.com#frag", ""},
		{"quiz.example.com%2f", ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePrefix: multi-value, traversal, protocol-relative, encoded smuggling.
	prefixCases := []struct {
		in   string
		want string
	}{
		{"/app, /other", "/app"},
		{", /other", ""},
		{"//evil.example.com", ""},
		{"/a/../b", ""},
		{"/a/./b", ""},
		{"/a/.", ""},
		{"/a%2Eb", ""},
		{"/a%2Fb", ""},
		{"/a%5cb", ""},
		{"/a%00b", ""},
		{"/a%0ab", ""},
		{"/a%252e", ""},
		{"/a?x=1", ""},
		{"/a#frag", ""},
	}
	for _, tc := range prefixCases {
		if got := sanitizePrefix(tc.in); got != tc.want {
			t.Errorf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL additional rejections.
	for _, bad := range []string{
		"",
		"   ",
		"ftp://quiz.example.com",
		"https://user:pass@quiz.example.com",
		"https://quiz.example.com/?",
		"https://quiz.example.com/?a=1",
		"https://quiz.example.com:65536",
		"https://quiz.example.com/a/../b",
		"https://quiz.example.com/a;b",
		"https://quiz.example.com/a%00b",
		"https://quiz.example.com/a%25b",
		"https://quiz.example.com/a%5cb",
		"https://quiz.example.com/a%2fb",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}

	// JoinURL with nil request and invalid/valid publicBaseURL.
	if got := JoinURL(nil, "", "ab23cd"); got != "http://localhost/?room=AB23CD" {
		t.Errorf("nil req empty base = %q", got)
	}
	if got := JoinURL(nil, "https://public.example.com/", "ab23cd"); got != "https://public.example.com/?room=AB23CD" {
		t.Errorf("nil req valid base = %q", got)
	}
	if got := JoinURL(nil, "javascript:alert(1)", "ab23cd"); got != "http://localhost/?room=AB23CD" {
		t.Errorf("nil req invalid base = %q", got)
	}

	// Multi-value X-Forwarded-* headers from trusted proxy take first value; invalid prefix dropped.
	req := httptest.NewRequest(http.MethodGet, "http://internal.example.com/qr", nil)
	req.RemoteAddr = "127.0.0.1:44000"
	req.Header.Set("X-Forwarded-Proto", "HTTPS, http")
	req.Header.Set("X-Forwarded-Host", "play.example.com, edge.example.com")
	req.Header.Set("X-Forwarded-Prefix", "/quiz/, /legacy")
	if got := JoinURL(req, "ftp://invalid.example.com", "cd45ef"); got != "https://play.example.com/quiz/?room=CD45EF" {
		t.Errorf("multi-value trusted JoinURL = %q", got)
	}

	reqBadPrefix := httptest.NewRequest(http.MethodGet, "http://direct.example.com/qr", nil)
	reqBadPrefix.RemoteAddr = "127.0.0.1:44001"
	reqBadPrefix.Header.Set("X-Forwarded-Prefix", "/../bad")
	if got := JoinURL(reqBadPrefix, "", "EF67GH"); got != "http://direct.example.com/?room=EF67GH" {
		t.Errorf("bad prefix JoinURL = %q", got)
	}
}

func TestQRHardenR248IfNoneMatchAndLRUSizeByteSemantics(t *testing.T) {
	etag := computeETag("https://quiz.example.com/?room=ABCDEF")

	// Middle tag with surrounding spaces matches; lowercase "w/" prefix and partial tag do not match.
	if !ifNoneMatchMatches(`"111",  `+etag+`  , "222"`, etag) {
		t.Errorf("expected middle tag match")
	}
	if !ifNoneMatchMatches(strings.Repeat(" ", maxIfNoneMatchLen+10)+"*"+strings.Repeat(" ", 10), etag) {
		t.Errorf("expected padded wildcard match after TrimSpace")
	}
	if ifNoneMatchMatches("w/"+etag, etag) {
		t.Errorf("expected lowercase w/ prefix rejected")
	}
	if ifNoneMatchMatches(etag[:len(etag)-1], etag) {
		t.Errorf("expected truncated partial ETag rejected")
	}

	// Size-based LRU eviction: capacity 2, access k1 promotes it, inserting k3 evicts k2.
	cSize := newPNGLRUCacheWithByteLimit(2, 1024)
	cSize.put("k1", []byte("one"))
	cSize.put("k2", []byte("two"))
	if _, ok := cSize.get("k1"); !ok {
		t.Fatalf("expected k1 present")
	}
	cSize.put("k3", []byte("three"))
	if _, ok := cSize.get("k2"); ok {
		t.Errorf("expected k2 evicted by maxSize LRU")
	}
	if _, ok := cSize.get("k1"); !ok {
		t.Errorf("expected k1 retained")
	}
	if _, ok := cSize.get("k3"); !ok {
		t.Errorf("expected k3 retained")
	}

	// Overwriting existing key with empty slice does not erase or evict it.
	cSize.put("k1", nil)
	if got, ok := cSize.get("k1"); !ok || string(got) != "one" {
		t.Errorf("empty overwrite altered k1: (%q, %v)", got, ok)
	}

	// Overwriting existing key with same size updates bytes without evicting sibling.
	cSize.put("k1", []byte("ONE"))
	if got, ok := cSize.get("k1"); !ok || string(got) != "ONE" {
		t.Errorf("same-size overwrite failed: (%q, %v)", got, ok)
	}
	if _, ok := cSize.get("k3"); !ok {
		t.Errorf("same-size overwrite should not evict k3")
	}

	// Exact maxBytes insert succeeds and clears older entries; maxBytes+1 is ignored without eviction.
	cByte := newPNGLRUCacheWithByteLimit(4, 8)
	cByte.put("a", []byte("1234"))
	cByte.put("b", []byte("5678"))
	cByte.put("too-big", []byte("123456789"))
	if _, ok := cByte.get("a"); !ok {
		t.Errorf("oversized put should not evict existing entry a")
	}
	cByte.put("b", []byte("ABCDEFGH"))
	if cByte.curBytes != 8 {
		t.Errorf("curBytes = %d, want 8", cByte.curBytes)
	}
	if _, ok := cByte.get("a"); ok {
		t.Errorf("expected a evicted when b grew to maxBytes")
	}
	if got, ok := cByte.get("b"); !ok || string(got) != "ABCDEFGH" {
		t.Errorf("b = (%q, %v), want (ABCDEFGH, true)", got, ok)
	}
}

func TestQRHardenR248HandlerCanceledContextCacheHitAndRoomClosed(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	room, err := hub.CreateRoom(r248QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.com")

	// Valid-format unknown room returns 404.
	reqMiss := httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZZZ/qr", nil)
	reqMiss.SetPathValue("code", "ZZZZZZ")
	recMiss := httptest.NewRecorder()
	h(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Errorf("unknown room code = %d, want 404", recMiss.Code)
	}

	// Pre-canceled context on cache miss exits cleanly without writing PNG body.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	reqCancel := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil).WithContext(cctx)
	reqCancel.SetPathValue("code", room.Code)
	recCancel := httptest.NewRecorder()
	h(recCancel, reqCancel)
	if recCancel.Body.Len() != 0 {
		t.Errorf("canceled cache miss wrote %d bytes, want 0", recCancel.Body.Len())
	}

	// First live GET populates cache; second GET returns identical bytes; non-matching ETag returns 200.
	req1 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req1.SetPathValue("code", room.Code)
	req1.Header.Set("If-None-Match", `"00000000000000000000000000000000"`)
	rec1 := httptest.NewRecorder()
	h(rec1, req1)
	if rec1.Code != http.StatusOK || !bytes.HasPrefix(rec1.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("first GET: code=%d len=%d", rec1.Code, rec1.Body.Len())
	}
	etag := rec1.Header().Get("ETag")

	req2 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	req2.SetPathValue("code", room.Code)
	rec2 := httptest.NewRecorder()
	h(rec2, req2)
	if rec2.Code != http.StatusOK || !bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()) {
		t.Errorf("cache hit mismatch: code=%d sameBytes=%v", rec2.Code, bytes.Equal(rec1.Body.Bytes(), rec2.Body.Bytes()))
	}

	// Exact ETag match and wildcard return 304 with expected headers and empty body.
	for _, inm := range []string{etag, "*"} {
		r304 := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
		r304.SetPathValue("code", room.Code)
		r304.Header.Set("If-None-Match", inm)
		rec304 := httptest.NewRecorder()
		h(rec304, r304)
		if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: code=%d len=%d, want 304 empty", inm, rec304.Code, rec304.Body.Len())
		}
		if rec304.Header().Get("Vary") == "" || rec304.Header().Get("Cache-Control") == "" {
			t.Errorf("missing cache headers on 304 for %q", inm)
		}
	}

	// After hub.Close(), room lookup returns 404.
	hub.Close()
	reqClosed := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqClosed.SetPathValue("code", room.Code)
	recClosed := httptest.NewRecorder()
	h(recClosed, reqClosed)
	if recClosed.Code != http.StatusNotFound {
		t.Errorf("closed hub code = %d, want 404", recClosed.Code)
	}
}

func TestQRHardenR248ConcurrentProxyVaryAndCacheChurnRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r248QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "")
	cache := newPNGLRUCacheWithByteLimit(4, 32)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				host := fmt.Sprintf("host-%d.example.com", (id+i)%3)
				prefix := fmt.Sprintf("/p%d", (id+i)%2)
				req := httptest.NewRequest(http.MethodGet, "http://internal.example.com/qr", nil)
				req.RemoteAddr = "127.0.0.1:45000"
				req.Header.Set("X-Forwarded-Host", host)
				req.Header.Set("X-Forwarded-Prefix", prefix)
				req.Header.Set("X-Forwarded-Proto", "https")
				req.SetPathValue("code", room.Code)
				rec := httptest.NewRecorder()
				h(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("g%d i%d status=%d, want 200", id, i, rec.Code)
					return
				}
				wantETag := computeETag("https://" + host + prefix + "/?room=" + room.Code)
				if gotETag := rec.Header().Get("ETag"); gotETag != wantETag {
					t.Errorf("g%d i%d ETag=%q, want %q", id, i, gotETag, wantETag)
					return
				}
				key := fmt.Sprintf("k-%d", (id+i)%6)
				cache.put(key, []byte("12345678"))
				cache.put(key, nil)
				_, _ = cache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
