package qr

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r245QRQuiz() *sheets.QuizSpec {
	return &sheets.QuizSpec{
		SheetID: "sheet-qr-r245-id",
		Title:   "QR R245 Quiz",
		Questions: []sheets.QuestionSpec{
			{
				Index:        0,
				Type:         sheets.QuestionTypeMCQ,
				Prompt:       "Question R245?",
				Options:      []string{"One", "Two"},
				CorrectIndex: 0,
				TimeSec:      15,
			},
		},
	}
}

func TestQRHardenR245UnsafeRunesHostPrefixAndBaseURLEdges(t *testing.T) {
	for _, s := range []string{"\u200b", "\u202e", "\u2028", "\u2029", "\x00", "\x7f", "\u0085", "\U000e0041"} {
		if !hasUnsafeRuneExceptInvalidUTF8("a" + s + "b") {
			t.Errorf("hasUnsafeRuneExceptInvalidUTF8(%q) = false, want true", s)
		}
	}
	if hasUnsafeRuneExceptInvalidUTF8("safe-path/123") {
		t.Errorf("expected ASCII string to be safe")
	}

	// sanitizeHost boundaries.
	host253 := strings.Repeat("a", 249) + ".com"
	hostCases := []struct {
		in   string
		want string
	}{
		{"  host1.example.com  ,  host2.example.com", "host1.example.com"},
		{"quiz.example.com:1", "quiz.example.com:1"},
		{"quiz.example.com:65535", "quiz.example.com:65535"},
		{"quiz.example.com:abc", ""},
		{"quiz.example.com:-1", ""},
		{":8080", ""},
		{"[]:8080", ""},
		{"quiz\u200b.example.com", ""},
		{"quiz\u2028.example.com", ""},
		{"quiz\xff.example.com", ""},
		{host253, host253},
		{host253 + "x", ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHost(tc.in); got != tc.want {
			t.Errorf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePrefix boundaries.
	prefix128 := "/" + strings.Repeat("p", 127)
	prefixCases := []struct {
		in   string
		want string
	}{
		{"/", ""},
		{"/quiz///", "/quiz"},
		{prefix128, prefix128},
		{prefix128 + "p", ""},
		{"no-leading-slash", ""},
		{"/a%0db", ""},
		{"/a%2fb", ""},
		{"/a\u200fb", ""},
		{"/a\u2029b", ""},
		{"/a@b", ""},
		{"/a;b", ""},
		{"/a\\b", ""},
		{"/\xffx", "/\xffx"}, // passed through so Handler returns 400
	}
	for _, tc := range prefixCases {
		if got := sanitizePrefix(tc.in); got != tc.want {
			t.Errorf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// sanitizePublicBaseURL boundaries.
	basePrefix := "https://quiz.example.com/"
	base512 := basePrefix + strings.Repeat("b", maxPublicBaseURLLen-len(basePrefix))
	baseCases := []struct {
		in   string
		want string
	}{
		{"https://quiz.example.com///", "https://quiz.example.com"},
		{"http://quiz.example.com:8080", "http://quiz.example.com:8080"},
		{base512, base512},
		{base512 + "x", ""},
		{"https://quiz.example.com/a%2eb", ""},
		{"https://quiz.example.com/./a", ""},
		{"https://quiz.example.com/a/.", ""},
		{"https://quiz.example.com/a\\b", ""},
		{"https://quiz.example.com/a#frag", ""},
		{"https://quiz.example.com/a\u200b", ""},
		{"https://quiz.example.com/\xff", ""},
	}
	for _, tc := range baseCases {
		if got := sanitizePublicBaseURL(tc.in); got != tc.want {
			t.Errorf("sanitizePublicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQRHardenR245JoinURLTLSFallbackAndPrecedence(t *testing.T) {
	// publicBaseURL overrides TLS, proxy headers, and r.Host; room code is trimmed/uppercased/escaped.
	req := httptest.NewRequest(http.MethodGet, "http://internal.example.com/qr", nil)
	req.TLS = &tls.ConnectionState{}
	req.RemoteAddr = "127.0.0.1:44444"
	req.Header.Set("X-Forwarded-Host", "proxy.example.com")
	if got := JoinURL(req, "https://public.example.com/sub/", " a b+c "); got != "https://public.example.com/sub/?room=A+B%2BC" {
		t.Errorf("publicBaseURL precedence = %q", got)
	}

	// Empty RemoteAddr counts as trustedProxy; r.TLS != nil forces https even if X-Forwarded-Proto is http.
	tlsReq := httptest.NewRequest(http.MethodGet, "https://internal.example.com/qr", nil)
	tlsReq.RemoteAddr = ""
	tlsReq.TLS = &tls.ConnectionState{}
	tlsReq.Header.Set("X-Forwarded-Proto", "http")
	tlsReq.Header.Set("X-Forwarded-Host", "play.example.com")
	tlsReq.Header.Set("X-Forwarded-Prefix", "/v2/")
	if got := JoinURL(tlsReq, "", "ab23cd"); got != "https://play.example.com/v2/?room=AB23CD" {
		t.Errorf("TLS + trusted proxy = %q", got)
	}

	// Invalid X-Forwarded-Proto/Host fall back to http + r.Host (or localhost if r.Host invalid).
	fallbackReq := httptest.NewRequest(http.MethodGet, "http://invalid-host:99999/qr", nil)
	fallbackReq.RemoteAddr = "127.0.0.1:44444"
	fallbackReq.Header.Set("X-Forwarded-Proto", "ftp")
	fallbackReq.Header.Set("X-Forwarded-Host", "bad host/slash")
	if got := JoinURL(fallbackReq, "", "ZX23CV"); got != "http://localhost/?room=ZX23CV" {
		t.Errorf("invalid host fallback = %q", got)
	}

	// Untrusted RFC 5737 peer cannot inject X-Forwarded-Proto, Host, or Prefix.
	untrusted := httptest.NewRequest(http.MethodGet, "http://direct.example.com/qr", nil)
	untrusted.RemoteAddr = "198.51.100.7:4321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	untrusted.Header.Set("X-Forwarded-Host", "spoof.example.com")
	untrusted.Header.Set("X-Forwarded-Prefix", "/spoof")
	if got := JoinURL(untrusted, "", "QW23ER"); got != "http://direct.example.com/?room=QW23ER" {
		t.Errorf("untrusted peer JoinURL = %q", got)
	}
}

func TestQRHardenR245ETagIfNoneMatchAndLRUCacheEdges(t *testing.T) {
	e1 := computeETag("https://quiz.example.com/?room=AAAAAA")
	e2 := computeETag("https://quiz.example.com/?room=BBBBBB")
	if !strings.HasPrefix(e1, `"`) || !strings.HasSuffix(e1, `"`) || len(e1) != 34 {
		t.Errorf("unexpected ETag format: %q", e1)
	}
	if e1 != computeETag("https://quiz.example.com/?room=AAAAAA") || e1 == e2 {
		t.Errorf("ETag determinism/uniqueness failed: e1=%q e2=%q", e1, e2)
	}

	// ifNoneMatchMatches: empty, wildcard, weak ETag, max length (4096 vs 4097), max tags (32 vs 33).
	if ifNoneMatchMatches("", e1) || ifNoneMatchMatches(e1, "") {
		t.Errorf("expected false for empty header or etag")
	}
	if !ifNoneMatchMatches("*", e1) || !ifNoneMatchMatches(" W/"+e1+" ", e1) {
		t.Errorf("expected wildcard and weak ETag match")
	}
	exact4096 := strings.Repeat("a", maxIfNoneMatchLen-len(e1)-1) + "," + e1
	if len(exact4096) != maxIfNoneMatchLen {
		t.Fatalf("len(exact4096) = %d, want %d", len(exact4096), maxIfNoneMatchLen)
	}
	if !ifNoneMatchMatches(exact4096, e1) {
		t.Errorf("expected match at exact maxIfNoneMatchLen")
	}
	if ifNoneMatchMatches("a"+exact4096, e1) {
		t.Errorf("expected false above maxIfNoneMatchLen")
	}

	tags31 := make([]string, maxIfNoneMatchTags-1)
	for i := range tags31 {
		tags31[i] = fmt.Sprintf(`"%032x"`, i)
	}
	if !ifNoneMatchMatches(strings.Join(tags31, ",")+","+e1, e1) {
		t.Errorf("expected match at tag #%d", maxIfNoneMatchTags)
	}
	tags32 := append(append([]string(nil), tags31...), `"ffffffffffffffffffffffffffffffff"`)
	if ifNoneMatchMatches(strings.Join(tags32, ",")+","+e1, e1) {
		t.Errorf("expected false at tag #%d", maxIfNoneMatchTags+1)
	}

	// LRU defaults and eviction semantics.
	def := newPNGLRUCacheWithByteLimit(0, 0)
	if def.maxSize != maxQRCacheEntries || def.maxBytes != maxQRCacheBytes {
		t.Errorf("default limits = (%d, %d), want (%d, %d)", def.maxSize, def.maxBytes, maxQRCacheEntries, maxQRCacheBytes)
	}

	c := newPNGLRUCacheWithByteLimit(4, 10)
	c.put("k1", []byte("1234"))
	c.put("k2", []byte("5678"))
	c.put("empty", nil)
	c.put("oversize", []byte("01234567890")) // > 10 bytes: ignored
	if _, ok := c.get("k1"); !ok {
		t.Fatalf("expected k1 present and promoted to MRU")
	}
	// Updating k1 with 7 bytes pushes total to 11 -> must evict k2 (LRU).
	c.put("k1", []byte("1234567"))
	if _, ok := c.get("k2"); ok {
		t.Errorf("expected k2 evicted after k1 grew")
	}
	if got, ok := c.get("k1"); !ok || string(got) != "1234567" {
		t.Errorf("k1 = (%q, %v), want (1234567, true)", got, ok)
	}
}

func TestQRHardenR245HandlerBoundariesAndHeaders(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r245QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	// Method not allowed & nil hub.
	h := Handler(hub, "https://quiz.example.com")
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: code=%d Allow=%q, want 405 GET, HEAD", method, rec.Code, rec.Header().Get("Allow"))
		}
	}
	nilHandler := Handler(nil, "")
	reqNil := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/qr", nil)
	reqNil.SetPathValue("code", room.Code)
	recNil := httptest.NewRecorder()
	nilHandler(recNil, reqNil)
	if recNil.Code != http.StatusServiceUnavailable {
		t.Errorf("nil hub: code=%d, want 503", recNil.Code)
	}

	// Empty, whitespace, and >maxQRRoomCodeLen room codes return 404.
	for _, badCode := range []string{"", "   ", strings.Repeat("A", maxQRRoomCodeLen+1)} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
		req.SetPathValue("code", badCode)
		rec := httptest.NewRecorder()
		h(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("badCode %q: code=%d, want 404", badCode, rec.Code)
		}
	}

	// Case-insensitive/padded GET returns valid PNG with expected headers.
	getReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	getReq.SetPathValue("code", " "+strings.ToLower(room.Code)+" ")
	getRec := httptest.NewRecorder()
	h(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET code=%d, want 200", getRec.Code)
	}
	body := getRec.Body.Bytes()
	if !bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")) {
		t.Errorf("response body does not start with PNG magic")
	}
	if getRec.Header().Get("Content-Length") != strconv.Itoa(len(body)) {
		t.Errorf("Content-Length=%q, want %d", getRec.Header().Get("Content-Length"), len(body))
	}
	if getRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("missing nosniff header")
	}
	etag := getRec.Header().Get("ETag")

	// HEAD returns 200 empty body; HEAD with matching If-None-Match returns 304.
	headReq := httptest.NewRequest(http.MethodHead, "/api/rooms/x/qr", nil)
	headReq.SetPathValue("code", room.Code)
	headRec := httptest.NewRecorder()
	h(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Type") != "image/png" {
		t.Errorf("HEAD: code=%d len=%d ct=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Type"))
	}
	head304 := httptest.NewRequest(http.MethodHead, "/api/rooms/x/qr", nil)
	head304.SetPathValue("code", room.Code)
	head304.Header.Set("If-None-Match", "W/"+etag)
	head304Rec := httptest.NewRecorder()
	h(head304Rec, head304)
	if head304Rec.Code != http.StatusNotModified {
		t.Errorf("HEAD 304: code=%d, want 304", head304Rec.Code)
	}

	// Exact maxQRPayloadBytes (512) succeeds; 513 returns 400.
	basePrefix := "https://quiz.example.com/"
	suffix := "/?room=" + room.Code
	exactBase := basePrefix + strings.Repeat("p", maxQRPayloadBytes-len(basePrefix)-len(suffix))
	exactHandler := Handler(hub, exactBase)
	exactReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	exactReq.SetPathValue("code", room.Code)
	exactRec := httptest.NewRecorder()
	exactHandler(exactRec, exactReq)
	if exactRec.Code != http.StatusOK {
		t.Errorf("exact maxQRPayloadBytes: code=%d, want 200", exactRec.Code)
	}

	overHandler := Handler(hub, exactBase+"p")
	overReq := httptest.NewRequest(http.MethodGet, "/api/rooms/x/qr", nil)
	overReq.SetPathValue("code", room.Code)
	overRec := httptest.NewRecorder()
	overHandler(overRec, overReq)
	if overRec.Code != http.StatusBadRequest {
		t.Errorf("over maxQRPayloadBytes: code=%d, want 400", overRec.Code)
	}

	// Invalid UTF-8 X-Forwarded-Prefix from trusted proxy fails closed with 400.
	dynHandler := Handler(hub, "")
	utf8Req := httptest.NewRequest(http.MethodGet, "http://quiz.example.com/qr", nil)
	utf8Req.RemoteAddr = "127.0.0.1:12345"
	utf8Req.Header.Set("X-Forwarded-Prefix", "/\xffbad")
	utf8Req.SetPathValue("code", room.Code)
	utf8Rec := httptest.NewRecorder()
	dynHandler(utf8Rec, utf8Req)
	if utf8Rec.Code != http.StatusBadRequest {
		t.Errorf("invalid UTF-8 prefix: code=%d, want 400", utf8Rec.Code)
	}
}

func TestQRHardenR245ConcurrentHandlerAndCacheRace(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(r245QRQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	h := Handler(hub, "https://quiz.example.com")
	etag := computeETag(JoinURL(nil, "https://quiz.example.com", room.Code))
	cache := newPNGLRUCacheWithByteLimit(8, 256)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				method := http.MethodGet
				if (id+i)%3 == 0 {
					method = http.MethodHead
				}
				req := httptest.NewRequest(method, "/api/rooms/"+room.Code+"/qr", nil)
				req.SetPathValue("code", room.Code)
				switch (id + i) % 4 {
				case 1:
					req.Header.Set("If-None-Match", etag)
				case 2:
					req.Header.Set("If-None-Match", "W/"+etag)
				case 3:
					req.Header.Set("If-None-Match", "*")
				}
				rec := httptest.NewRecorder()
				h(rec, req)
				if rec.Code != http.StatusOK && rec.Code != http.StatusNotModified {
					t.Errorf("g%d i%d unexpected status %d", id, i, rec.Code)
					return
				}
				key := fmt.Sprintf("k-%d", (id+i)%10)
				cache.put(key, []byte("0123456789abcdef"))
				_, _ = cache.get(key)
			}
		}(g)
	}
	wg.Wait()
}
