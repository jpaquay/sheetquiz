package main

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
)

type r242StatusRecorder struct {
	header  http.Header
	interim []int
	code    int
	body    bytes.Buffer
}

func newR242StatusRecorder() *r242StatusRecorder {
	return &r242StatusRecorder{header: make(http.Header)}
}

func (r *r242StatusRecorder) Header() http.Header { return r.header }

func (r *r242StatusRecorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		r.interim = append(r.interim, status)
		return
	}
	if r.code == 0 {
		r.code = status
	}
}

func (r *r242StatusRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(p)
}

func TestServerHardenR242StaticETagGzipAndCacheControl(t *testing.T) {
	// ifNoneMatchMatches / ifNoneMatchHeaderMatches edge cases.
	etag := `"r242-abc"`
	if !ifNoneMatchMatches("*", etag) {
		t.Fatalf("expected wildcard ETag match")
	}
	if !ifNoneMatchMatches(`W/"other", W/"r242-abc"`, etag) {
		t.Fatalf("expected weak ETag list match")
	}
	if ifNoneMatchMatches(`"other"`, etag) || ifNoneMatchMatches("", etag) || ifNoneMatchMatches(etag, "") {
		t.Fatalf("unexpected ETag mismatch result")
	}
	if !ifNoneMatchHeaderMatches([]string{`"no"`, `W/` + etag}, etag) {
		t.Fatalf("expected multi-header ETag match")
	}

	// acceptsGzip quality parsing edge cases.
	gzipCases := []struct {
		hdr  string
		want bool
	}{
		{"gzip", true},
		{"br, GZIP;q=0.5", true},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=1.5", false},
		{"gzip;q=NaN", false},
		{"gzip;q=bad", false},
		{"deflate, br", false},
		{"", false},
	}
	for _, tc := range gzipCases {
		if got := acceptsGzip(tc.hdr); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
		}
	}

	// Interim 1xx response must not finalize gzip compression or Cache-Control.
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true,"payload":"` + strings.Repeat("x", 128) + `"}`))
	})
	hashes := map[string]string{"app.js": "deadbeef"}
	handler := cacheControlMiddlewareWithHashes(hashes, gzipMiddleware(inner))

	rec := newR242StatusRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/app.js?v=deadbeef", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	handler.ServeHTTP(rec, req)
	if len(rec.interim) != 1 || rec.interim[0] != http.StatusEarlyHints || rec.code != http.StatusOK {
		t.Fatalf("expected interim=[103] final=200, got interim=%v final=%d", rec.interim, rec.code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding after 103 interim, got %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("expected immutable cache-control, got %q", rec.Header().Get("Cache-Control"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unzipped, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(unzipped), `"ok":true`) {
		t.Fatalf("unexpected unzipped body: code=%d rawLen=%d err=%v body=%q", rec.code, rec.body.Len(), err, string(unzipped))
	}

	// Mismatched hash gets short TTL; 404 and 302 get no-store; 304 keeps public TTL.
	recShort := httptest.NewRecorder()
	reqShort := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/app.js?v=stale", nil)
	cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recShort, reqShort)
	if got := recShort.Header().Get("Cache-Control"); got != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf("expected short public cache-control, got %q", got)
	}
	for _, tc := range []struct {
		status int
		want   string
	}{
		{http.StatusNotFound, "no-store"},
		{http.StatusFound, "no-store"},
		{http.StatusNotModified, "public, max-age=31536000, immutable"},
	} {
		rr := httptest.NewRecorder()
		rq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/app.js?v=deadbeef", nil)
		cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		})).ServeHTTP(rr, rq)
		if got := rr.Header().Get("Cache-Control"); got != tc.want {
			t.Errorf("status %d Cache-Control=%q, want %q", tc.status, got, tc.want)
		}
	}

	// gzipMiddleware skips HEAD, Range, health paths, binary extensions, and /qr.
	for _, tc := range []struct {
		method string
		target string
		rng    string
	}{
		{http.MethodHead, "/data.json", ""},
		{http.MethodGet, "/data.json", "bytes=0-10"},
		{http.MethodGet, "/healthz", ""},
		{http.MethodGet, "/api/healthz", ""},
		{http.MethodGet, "/readyz", ""},
		{http.MethodGet, "/img/logo.png", ""},
		{http.MethodGet, "/fonts/a.woff2", ""},
		{http.MethodGet, "/api/rooms/ABCD/qr", ""},
	} {
		rr := httptest.NewRecorder()
		rq := httptest.NewRequest(tc.method, tc.target, nil)
		rq.Header.Set("Accept-Encoding", "gzip")
		if tc.rng != "" {
			rq.Header.Set("Range", tc.rng)
		}
		gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"hello":"world"}`))
		})).ServeHTTP(rr, rq)
		if rr.Header().Get("Content-Encoding") == "gzip" {
			t.Errorf("expected gzip skipped for %s %s (range=%q)", tc.method, tc.target, tc.rng)
		}
	}

	// Concurrent serveStaticEntry stress under -race.
	entry := newStaticAssetEntry("app.js", []byte(strings.Repeat("console.log('r242');\n", 100)))
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				rr := httptest.NewRecorder()
				var rq *http.Request
				switch i % 4 {
				case 0:
					rq = httptest.NewRequest(http.MethodGet, "/app.js", nil)
					rq.Header.Set("Accept-Encoding", "gzip")
				case 1:
					rq = httptest.NewRequest(http.MethodGet, "/app.js", nil)
					rq.Header.Set("If-None-Match", "W/"+entry.etag)
				case 2:
					rq = httptest.NewRequest(http.MethodGet, "/app.js", nil)
					rq.Header.Set("Range", "bytes=0-19")
				default:
					rq = httptest.NewRequest(http.MethodHead, "/app.js", nil)
				}
				serveStaticEntry(rr, rq, "app.js", entry)
				switch i % 4 {
				case 0:
					if rr.Code != http.StatusOK || rr.Header().Get("Content-Encoding") != "gzip" {
						t.Errorf("worker %d case 0 unexpected code=%d enc=%q", id, rr.Code, rr.Header().Get("Content-Encoding"))
					}
				case 1:
					if rr.Code != http.StatusNotModified {
						t.Errorf("worker %d case 1 unexpected code=%d", id, rr.Code)
					}
				case 2:
					if rr.Code != http.StatusPartialContent || rr.Body.Len() != 20 {
						t.Errorf("worker %d case 2 unexpected code=%d len=%d", id, rr.Code, rr.Body.Len())
					}
				default:
					if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
						t.Errorf("worker %d case 3 unexpected code=%d len=%d", id, rr.Code, rr.Body.Len())
					}
				}
			}
		}(w)
	}
	wg.Wait()
}

func TestServerHardenR242MultipartAndCSVEdges(t *testing.T) {
	// Multipart parsing: file upload overrides form field, bool/int fields parsed cleanly.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("questions", "q.csv")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte("question,choice_a,choice_b,answer\nQ1,A,B,A\n"))
	_ = mw.WriteField("questions", "should-be-ignored")
	_ = mw.WriteField("title", "  Demo, \"Quiz\"  ")
	_ = mw.WriteField("scoring_mode", "speed")
	_ = mw.WriteField("default_time_sec", "25")
	_ = mw.WriteField("wait_for_read", "true")
	_ = mw.WriteField("practice_count", "2")
	_ = mw.Close()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	parsed, status, err := parseCreateRoomMultipart(rec, req)
	if err != nil || status != 0 {
		t.Fatalf("parseCreateRoomMultipart failed: status=%d err=%v", status, err)
	}
	if !strings.Contains(parsed.QuestionsCSV, "Q1,A,B,A") {
		t.Fatalf("expected file part precedence, got %q", parsed.QuestionsCSV)
	}
	if parsed.DefaultTimeSec != 25 || parsed.PracticeCount != 2 || parsed.WaitForRead == nil || !*parsed.WaitForRead {
		t.Fatalf("unexpected parsed metadata: %+v", parsed)
	}

	// Non-integer default_time_sec returns 422.
	var badBody bytes.Buffer
	bmw := multipart.NewWriter(&badBody)
	_ = bmw.WriteField("default_time_sec", "not-a-number")
	_ = bmw.Close()
	badReq := httptest.NewRequest(http.MethodPost, "/api/rooms", &badBody)
	badReq.Header.Set("Content-Type", bmw.FormDataContentType())
	if _, st, err := parseCreateRoomMultipart(httptest.NewRecorder(), badReq); st != http.StatusUnprocessableEntity || err == nil {
		t.Fatalf("expected 422 for bad default_time_sec, got status=%d err=%v", st, err)
	}

	// synthesizeMetaCSV quoting and empty skip.
	if empty, err := synthesizeMetaCSV("  ", "", 0); err != nil || empty != "" {
		t.Fatalf("expected empty meta csv, got %q err=%v", empty, err)
	}
	metaCSV, err := synthesizeMetaCSV(`Demo, "Quiz"`, "flat", 0)
	if err != nil {
		t.Fatalf("synthesizeMetaCSV: %v", err)
	}
	rows, err := csv.NewReader(strings.NewReader(metaCSV)).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][0] != `Demo, "Quiz"` || rows[1][1] != "" || rows[1][2] != "flat" {
		t.Fatalf("unexpected synthesized meta CSV rows: err=%v rows=%v", err, rows)
	}

	// sanitizeCSVCell formula injection + Unicode obfuscation defenses.
	for _, dangerous := range []string{
		"=1+1", "+cmd", "-5", "@SUM(A1)", "|calc",
		"\t=1", "\r=1", "\n=1",
		"\u200b\uff1d1+1", "\u00a0\u221210", " \ufe62cmd",
	} {
		if got := sanitizeCSVCell(dangerous); !strings.HasPrefix(got, "'") {
			t.Errorf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", dangerous, got)
		}
	}
	if got := sanitizeCSVCell("Player-42"); got != "Player-42" {
		t.Errorf("sanitizeCSVCell altered safe value: %q", got)
	}

	// sanitizeFilenameCode filtering, truncation, and fallback.
	if got := sanitizeFilenameCode("ab-12_!@#"); got != "12" {
		t.Errorf("sanitizeFilenameCode filtered unexpected: %q", got)
	}
	if got := sanitizeFilenameCode(strings.Repeat("A", 50)); len(got) != 32 {
		t.Errorf("expected truncation to 32, got %d", len(got))
	}
	if got := sanitizeFilenameCode("---"); got != "ROOM" {
		t.Errorf("expected fallback ROOM, got %q", got)
	}
}

func TestServerHardenR242RateLimiterWSAndCSRFConcurrency(t *testing.T) {
	// ipRateLimiter deterministic clock: eviction, stale TTL, refill cap, backwards clock.
	var mu sync.Mutex
	cur := time.Date(2027, 4, 1, 12, 0, 0, 0, time.UTC)
	lim := newIPRateLimiterWithCap(2, 10*time.Second, 3)
	lim.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		mu.Lock()
		cur = cur.Add(d)
		mu.Unlock()
	}

	if !lim.Allow("198.51.100.1") || !lim.Allow("198.51.100.1") || lim.Allow("198.51.100.1") {
		t.Fatalf("expected burst=2 enforcement")
	}
	// Backwards clock must not refill tokens.
	advance(-5 * time.Second)
	if lim.Allow("198.51.100.1") {
		t.Fatalf("backwards clock should not grant token")
	}
	// Fill cap=3 and evict least-recently-seen entry on 4th distinct IP.
	advance(5 * time.Second)
	lim.Allow("198.51.100.2")
	lim.Allow("198.51.100.3")
	lim.Allow("198.51.100.1") // refresh .1 so .2 is LRU
	lim.Allow("198.51.100.4")
	lim.mu.Lock()
	_, has2 := lim.buckets["198.51.100.2"]
	bucketCount := len(lim.buckets)
	lim.mu.Unlock()
	if has2 || bucketCount != 3 {
		t.Fatalf("expected LRU entry .2 evicted with cap=3, has2=%v count=%d", has2, bucketCount)
	}
	// Stale TTL eviction.
	advance(defaultRateLimitStaleTTL + time.Minute)
	lim.Allow("198.51.100.5")
	lim.mu.Lock()
	afterStale := len(lim.buckets)
	lim.mu.Unlock()
	if afterStale != 1 {
		t.Fatalf("expected stale buckets evicted leaving only 1, got %d", afterStale)
	}

	// Concurrent Allow under -race.
	var wg sync.WaitGroup
	for w := 0; w < 20; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				ip := "203.0.113." + string(rune('1'+(id+i)%9))
				_ = lim.Allow(ip)
			}
		}(w)
	}
	wg.Wait()

	// clientIP right-to-left XFF walk + IPv6 /64 normalization + untrusted RemoteAddr.
	rTrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	rTrusted.RemoteAddr = "127.0.0.1:4444"
	rTrusted.Header.Add("X-Forwarded-For", "198.51.100.42, 100.64.0.5, 127.0.0.1")
	if got := clientIP(rTrusted); got != "198.51.100.42" {
		t.Fatalf("clientIP trusted XFF = %q, want 198.51.100.42", got)
	}
	rV6 := httptest.NewRequest(http.MethodGet, "/", nil)
	rV6.RemoteAddr = "127.0.0.1:4444"
	rV6.Header.Set("X-Forwarded-For", "2001:db8:abcd:0012::99")
	if got := clientIP(rV6); got != "2001:db8:abcd:12::" {
		t.Fatalf("clientIP IPv6 /64 = %q, want 2001:db8:abcd:12::", got)
	}
	rUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	rUntrusted.RemoteAddr = "203.0.113.7:5555"
	rUntrusted.Header.Set("X-Forwarded-For", "198.51.100.99")
	if got := clientIP(rUntrusted); got != "203.0.113.7" {
		t.Fatalf("clientIP untrusted XFF = %q, want 203.0.113.7", got)
	}

	// wsConnTracker concurrent acquire/release with atomic cap and over-release safety.
	var limit atomic.Int32
	limit.Store(4)
	limitVal := int32(4)
	tracker := &wsConnTracker{limit: &limitVal}
	for i := 0; i < 10; i++ {
		tracker.release() // must never drop below zero
	}
	if tracker.active.Load() != 0 {
		t.Fatalf("tracker active dropped below 0: %d", tracker.active.Load())
	}
	var granted atomic.Int32
	for w := 0; w < 24; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tracker.acquire() {
				granted.Add(1)
				time.Sleep(5 * time.Millisecond)
				tracker.release()
			}
		}()
	}
	wg.Wait()
	if granted.Load() > limit.Load() || tracker.active.Load() != 0 {
		t.Fatalf("tracker invariant violated: granted=%d limit=%d active=%d", granted.Load(), limit.Load(), tracker.active.Load())
	}
	var nilTracker *wsConnTracker
	if !nilTracker.acquire() {
		t.Fatalf("expected nil tracker acquire=true")
	}

	// decodeWSInbound edge cases.
	if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":0}`)); ok {
		t.Fatalf("expected PLAYER_ANSWER without question_index rejected")
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2}`)); !ok || msg.QuestionIndex != 2 || msg.Choice != -1 {
		t.Fatalf("expected omitted choice=-1, got ok=%v msg=%+v", ok, msg)
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":0}`)); !ok || msg.Choice != 0 {
		t.Fatalf("expected explicit choice=0 preserved, got ok=%v msg=%+v", ok, msg)
	}

	// csrfOriginGuard + isTrustedOriginHost edges.
	okNext := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	guard := csrfOriginGuard([]string{"quiz.example.com"}, okNext)
	csrfCases := []struct {
		name       string
		remoteAddr string
		proto      string
		origins    []string
		fwdHost    string
		fetchSite  string
		wantCode   int
	}{
		{"duplicate origin", "127.0.0.1:1234", "https", []string{"https://quiz.example.com", "https://quiz.example.com"}, "", "", http.StatusForbidden},
		{"http origin on https", "127.0.0.1:1234", "https", []string{"http://quiz.example.com"}, "", "", http.StatusForbidden},
		{"cross-site sec-fetch-site", "127.0.0.1:1234", "https", nil, "", "cross-site", http.StatusForbidden},
		{"trusted proxy fwd host", "127.0.0.1:1234", "https", []string{"https://host.example.com"}, "host.example.com", "", http.StatusOK},
		{"untrusted proxy fwd host", "203.0.113.9:1234", "https", []string{"https://host.example.com"}, "host.example.com", "", http.StatusForbidden},
	}
	for _, tc := range csrfCases {
		rr := httptest.NewRecorder()
		rq := httptest.NewRequest(http.MethodPost, "https://other.example.com/api/rooms", nil)
		rq.RemoteAddr = tc.remoteAddr
		rq.Host = "other.example.com"
		if tc.proto != "" {
			rq.Header.Set("X-Forwarded-Proto", tc.proto)
		}
		for _, o := range tc.origins {
			rq.Header.Add("Origin", o)
		}
		if tc.fwdHost != "" {
			rq.Header.Set("X-Forwarded-Host", tc.fwdHost)
		}
		if tc.fetchSite != "" {
			rq.Header.Set("Sec-Fetch-Site", tc.fetchSite)
		}
		guard.ServeHTTP(rr, rq)
		if rr.Code != tc.wantCode {
			t.Errorf("%s: got %d, want %d", tc.name, rr.Code, tc.wantCode)
		}
	}

	// Host proxy strips spoofed X-SheetQuiz-* headers and signs fresh proxy attestation.
	var gotSpoof, gotProxyJWT, gotProxyAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSpoof = r.Header.Get("X-SheetQuiz-Spoof")
		gotProxyJWT = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	targetURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	proxySecret := []byte("r242-host-proxy-secret-32-bytes!!")
	proxyHandler := newHostProxyHandlerWithTransport(targetURL, auth.NewIAPVerifier(auth.IAPConfig{Required: false}), proxySecret, nil)
	proxyReq := httptest.NewRequest(http.MethodGet, "https://host.example.com/api/auth/me", nil)
	proxyReq.RemoteAddr = "127.0.0.1:9000"
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq.Header.Set("X-SheetQuiz-Spoof", "injected")
	proxyReq.Header.Set(auth.ProxyIAPAssertionHeader, "spoofed.jwt.value")
	proxyReq.Header.Set(auth.IAPAssertionHeader, "real.header.jwt")
	proxyRec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(proxyRec, proxyReq)
	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxy status=%d", proxyRec.Code)
	}
	if gotSpoof != "" {
		t.Fatalf("expected spoofed X-SheetQuiz-Spoof stripped, got %q", gotSpoof)
	}
	if gotProxyJWT != "real.header.jwt" || !auth.VerifyProxyAssertion(proxySecret, gotProxyJWT, gotProxyAuth, time.Now().UTC()) {
		t.Fatalf("expected valid signed proxy attestation, got jwt=%q auth=%q", gotProxyJWT, gotProxyAuth)
	}
}
