package qr

import (
	"bytes"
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

func r252QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r252-id",
		Title:   "QR R252 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R252?",
				Options:      []string{"One", "Two"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestQRHardenR252SanitizerLengthAndUnicodeBoundaries(t *testing.T) {
	// sanitizePrefix strips trailing slashes BEFORE the 128-byte length check.
	prefix128 := "/" + strings.Repeat("a", 127)
	if got := sanitizePrefix(prefix128 + "///"); got != prefix128 {
		t.Errorf("sanitizePrefix(128 + trailing slashes) len=%d, want %d", len(got), len(prefix128))
	}
	if got := sanitizePrefix("/" + strings.Repeat("a", 128)); got != "" {
		t.Errorf("sanitizePrefix(129) = %q, want empty", got)
	}
	for _, bad := range []string{"/a%0Db", "/a%0db", "/a%2Eb", "/a%5Cb", "/a\u2028b", "/a\u2029b", "/a\\b", "/a@b"} {
		if got := sanitizePrefix(bad); got != "" {
			t.Errorf("sanitizePrefix(%q) = %q, want empty", bad, got)
		}
	}

	// sanitizeHost length boundary (253 allowed, 254 rejected) and port limits.
	host253 := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
	if len(host253) != 253 {
		t.Fatalf("host253 len = %d, want 253", len(host253))
	}
	if got := sanitizeHost(host253); got != host253 {
		t.Errorf("sanitizeHost(253) = %q, want accepted", got)
	}
	if got := sanitizeHost(host253 + "e"); got != "" {
		t.Errorf("sanitizeHost(254) = %q, want empty", got)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"example.test:1", "example.test:1"},
		{"example.test:65535", "example.test:65535"},
		{"example.test:-1", ""},
		{"example.test:abc", ""},
		{"[2001:db8::1]:0", ""},
		{"[2001:db8::1]:65536", ""},
	} {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL trims trailing slashes before checking maxPublicBaseURLLen (512).
	basePrefix := "https://example.test/"
	base512 := basePrefix + strings.Repeat("p", maxPublicBaseURLLen-len(basePrefix))
	if got := sanitizePublicBaseURL(base512 + "///"); got != base512 {
		t.Errorf("sanitizePublicBaseURL(512 + trailing slashes) len=%d, want %d", len(got), len(base512))
	}
	if got := sanitizePublicBaseURL(base512 + "q"); got != "" {
		t.Errorf("sanitizePublicBaseURL(513) = %q, want empty", got)
	}
	for _, bad := range []string{
		"https://example.test/a/./b",
		"https://example.test/a/.",
		"https://example.test/a%0db",
		"https://example.test/a%0ab",
		"https://example.test/a%2eb",
		"https://example.test/a\u2028b",
		"http://example.test/a#frag",
		"http://example.test/a\\b",
	} {
		if got := sanitizePublicBaseURL(bad); got != "" {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want empty", bad, got)
		}
	}
}

func TestQRHardenR252JoinURLTrustFallbacksAndQueryEscaping(t *testing.T) {
	// Untrusted proxy ignores valid X-Forwarded-* headers completely.
	untrusted := httptest.NewRequest(http.MethodGet, "http://app.example.test/qr", nil)
	untrusted.RemoteAddr = "203.0.113.42:54321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	untrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(untrusted, "", "ab23cd"); got != "http://app.example.test/?room=AB23CD" {
		t.Errorf("untrusted JoinURL = %q, want http://app.example.test/?room=AB23CD", got)
	}

	// Trusted proxy with invalid X-Forwarded-Host and invalid r.Host falls back to localhost.
	fallback := httptest.NewRequest(http.MethodGet, "http://internal.example.test/qr", nil)
	fallback.RemoteAddr = "127.0.0.1:41000"
	fallback.Host = ":8080"
	fallback.Header.Set("X-Forwarded-Host", "bad host:99999")
	fallback.Header.Set("X-Forwarded-Proto", "HTTPS, invalid")
	if got := JoinURL(fallback, "", "  cd45ef  "); got != "https://localhost/?room=CD45EF" {
		t.Errorf("fallback JoinURL = %q, want https://localhost/?room=CD45EF", got)
	}

	// roomCode containing query delimiters is uppercased, trimmed, and QueryEscaped.
	escaped := JoinURL(nil, "https://public.example.test", "  ab&evil=1  ")
	if escaped != "https://public.example.test/?room=AB%26EVIL%3D1" {
		t.Errorf("escaped JoinURL = %q", escaped)
	}

	// Valid publicBaseURL ignores trusted proxy headers including invalid UTF-8 prefix.
	withBase := httptest.NewRequest(http.MethodGet, "http://internal.example.test/qr", nil)
	withBase.RemoteAddr = "127.0.0.1:41001"
	withBase.Header.Set("X-Forwarded-Host", "other.example.test")
	withBase.Header.Set("X-Forwarded-Prefix", "/bad\xffprefix")
	if got := JoinURL(withBase, "https://fixed.example.test/quiz/", "ef67gh"); got != "https://fixed.example.test/quiz/?room=EF67GH" {
		t.Errorf("publicBaseURL JoinURL = %q", got)
	}
}

func TestQRHardenR252ETagIfNoneMatchAndLRUCacheShrinkEdges(t *testing.T) {
	etag := computeETag("https://example.test/?room=AB23CD")
	if len(etag) != 34 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		t.Fatalf("unexpected ETag format: %q (len=%d)", etag, len(etag))
	}

	// Empty ETag must never match even wildcard "*".
	if ifNoneMatchMatches("*", "") {
		t.Error("expected empty etag not to match *")
	}
	if ifNoneMatchMatches(",,,", etag) || ifNoneMatchMatches("   \t  ", etag) {
		t.Error("expected empty/comma-only If-None-Match not to match")
	}

	// Match at start of exact maxIfNoneMatchLen string vs maxIfNoneMatchLen+1.
	prefixMatch := etag + "," + strings.Repeat("x", maxIfNoneMatchLen-len(etag)-1)
	if len(prefixMatch) != maxIfNoneMatchLen {
		t.Fatalf("prefixMatch len = %d, want %d", len(prefixMatch), maxIfNoneMatchLen)
	}
	if !ifNoneMatchMatches(prefixMatch, etag) {
		t.Error("expected match at start of maxIfNoneMatchLen header")
	}
	if ifNoneMatchMatches(prefixMatch+"x", etag) {
		t.Error("expected false above maxIfNoneMatchLen")
	}

	// Weak tag at 32nd position matches; 33rd is ignored.
	parts := make([]string, maxIfNoneMatchTags-1)
	for i := range parts {
		parts[i] = fmt.Sprintf(`"%04x"`, i)
	}
	list32 := strings.Join(parts, ", ") + ", \tW/" + etag + "\t"
	if !ifNoneMatchMatches(list32, etag) {
		t.Errorf("expected weak tag match at position %d", maxIfNoneMatchTags)
	}
	list33 := `"ffff", ` + list32
	if ifNoneMatchMatches(list33, etag) {
		t.Errorf("expected tag at position %d ignored", maxIfNoneMatchTags+1)
	}

	// Negative limits fall back to defaults.
	neg := newPNGLRUCacheWithByteLimit(-5, -10)
	if neg.maxSize != maxQRCacheEntries || neg.maxBytes != maxQRCacheBytes {
		t.Fatalf("negative cache limits produced maxSize=%d maxBytes=%d", neg.maxSize, neg.maxBytes)
	}

	// Overwriting existing key with smaller value frees byte budget for sibling entry.
	c := newPNGLRUCacheWithByteLimit(4, 8)
	c.put("empty", nil)
	if _, ok := c.get("empty"); ok {
		t.Error("empty put on new key must be ignored")
	}
	c.put("a", []byte("12345678"))
	if c.curBytes != 8 {
		t.Fatalf("curBytes = %d, want 8", c.curBytes)
	}
	c.put("a", []byte("123456"))
	if c.curBytes != 6 {
		t.Fatalf("curBytes after shrink = %d, want 6", c.curBytes)
	}
	c.put("b", []byte("78"))
	if c.curBytes != 8 {
		t.Fatalf("curBytes after sibling = %d, want 8", c.curBytes)
	}
	if _, ok := c.get("a"); !ok {
		t.Error("expected shrunk entry a retained")
	}
	if _, ok := c.get("b"); !ok {
		t.Error("expected new entry b present")
	}
}

func TestQRHardenR252HandlerMethodsHeadersAndPublicBaseIsolation(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r252QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	h := Handler(hub, "https://static.example.test/quiz/")

	// OPTIONS rejected with 405 and Allow header.
	optReq := httptest.NewRequest(http.MethodOptions, "/api/rooms/"+room.Code+"/qr", nil)
	optReq.SetPathValue("code", room.Code)
	optRec := httptest.NewRecorder()
	h(optRec, optReq)
	if optRec.Code != http.StatusMethodNotAllowed || optRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("OPTIONS: code=%d allow=%q, want 405 GET, HEAD", optRec.Code, optRec.Header().Get("Allow"))
	}

	// Lowercase + whitespace-padded room code resolves to active room.
	headReq := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
	headReq.SetPathValue("code", "  "+strings.ToLower(room.Code)+"  ")
	headRec := httptest.NewRecorder()
	h(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD: code=%d len=%d, want 200 empty", headRec.Code, headRec.Body.Len())
	}
	if headRec.Header().Get("Content-Type") != "image/png" || headRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("HEAD headers unexpected: content-type=%q nosniff=%q", headRec.Header().Get("Content-Type"), headRec.Header().Get("X-Content-Type-Options"))
	}
	headETag := headRec.Header().Get("ETag")

	// Exact maxQRRoomCodeLen (32) and maxQRRoomCodeLen+1 (33) return 404.
	for _, n := range []int{maxQRRoomCodeLen, maxQRRoomCodeLen + 1} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		req.SetPathValue("code", strings.Repeat("Z", n))
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("code len %d: status=%d, want 404", n, rec.Code)
		}
	}

	// Varying trusted X-Forwarded-* headers (including invalid UTF-8 prefix) do not alter ETag or fail when publicBaseURL is set.
	getReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	getReq.RemoteAddr = "127.0.0.1:42000"
	getReq.Header.Set("X-Forwarded-Host", "spoof.example.test")
	getReq.Header.Set("X-Forwarded-Prefix", "/bad\xff")
	getReq.Header.Set("X-Forwarded-Proto", "http")
	getReq.SetPathValue("code", room.Code)
	getRec := httptest.NewRecorder()
	h(getRec, getReq)
	if getRec.Code != http.StatusOK || !bytes.HasPrefix(getRec.Body.Bytes(), []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("GET with publicBaseURL: code=%d len=%d", getRec.Code, getRec.Body.Len())
	}
	if getRec.Header().Get("ETag") != headETag {
		t.Fatalf("ETag mismatch: got %q want %q", getRec.Header().Get("ETag"), headETag)
	}
	if getRec.Header().Get("Content-Length") != fmt.Sprintf("%d", getRec.Body.Len()) {
		t.Fatalf("Content-Length=%q, want %d", getRec.Header().Get("Content-Length"), getRec.Body.Len())
	}
}

func TestQRHardenR252ConcurrentMixedMethodsAndShrinkCacheRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r252QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://concurrent.example.test")
	wantETag := computeETag("https://concurrent.example.test/?room=" + room.Code)
	cache := newPNGLRUCacheWithByteLimit(3, 12)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 16; i++ {
				switch (id + i) % 5 {
				case 0:
					req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
					rec := httptest.NewRecorder()
					h(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("GET status=%d, want 200", rec.Code)
					}
				case 1:
					req := httptest.NewRequest(http.MethodHead, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
					rec := httptest.NewRecorder()
					h(rec, req)
					if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
						t.Errorf("HEAD status=%d len=%d", rec.Code, rec.Body.Len())
					}
				case 2:
					req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
					req.Header.Set("If-None-Match", "W/"+wantETag)
					rec := httptest.NewRecorder()
					h(rec, req)
					if rec.Code != http.StatusNotModified {
						t.Errorf("304 status=%d, want 304", rec.Code)
					}
				case 3:
					req := httptest.NewRequest(http.MethodOptions, "/api/rooms/"+room.Code+"/qr", nil)
					req.SetPathValue("code", room.Code)
					rec := httptest.NewRecorder()
					h(rec, req)
					if rec.Code != http.StatusMethodNotAllowed {
						t.Errorf("OPTIONS status=%d, want 405", rec.Code)
					}
				default:
					req := httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZZZ/qr", nil)
					req.SetPathValue("code", "ZZZZZZ")
					rec := httptest.NewRecorder()
					h(rec, req)
					if rec.Code != http.StatusNotFound {
						t.Errorf("miss status=%d, want 404", rec.Code)
					}
				}
				k := fmt.Sprintf("k%d", (id+i)%5)
				cache.put(k, []byte("123456"))
				cache.put(k, []byte("12"))
				_, _ = cache.get(k)
			}
		}(g)
	}
	wg.Wait()
}
