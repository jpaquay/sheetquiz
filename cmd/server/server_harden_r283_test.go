package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
)

type r283InterimWriter struct {
	hdr      http.Header
	interims []int
	status   int
	body     bytes.Buffer
}

func (w *r283InterimWriter) Header() http.Header { return w.hdr }
func (w *r283InterimWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.interims = append(w.interims, code)
		return
	}
	if w.status == 0 {
		w.status = code
	}
}
func (w *r283InterimWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.body.Write(p)
}

func r283Multipart(t *testing.T, fields map[string]string, files map[string][]byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	for k, data := range files {
		fw, err := mw.CreateFormFile(k, k+".csv")
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", k, err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return mw.FormDataContentType(), &buf
}

func TestServerHardenR283GzipAndCacheControlInterim1xxEdges(t *testing.T) {
	acceptCases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{"br, deflate", false},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=1.5", false},
		{"gzip;q=-0.1", false},
		{"gzip;q=NaN", false},
		{"gzip;q=invalid", false},
		{"gzip;q=0.5;ext=1", true},
		{"br, GZIP;q=0.2", true},
		{"gzip;q=1.0", true},
	}
	for _, tc := range acceptCases {
		if got := acceptsGzip(tc.header); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}

	// Interim 103 response must not lock gzip decisions before the final 200.
	gzHandler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/early":
			w.Header().Add("Link", "</styles.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, strings.Repeat("early-hints-body-", 16))
		case "/sniff-text":
			_, _ = io.WriteString(w, "plain text response without explicit header")
		case "/sniff-png":
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0})
		case "/preset-br":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "br")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "already-compressed")
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/notmod":
			w.WriteHeader(http.StatusNotModified)
		case "/redir":
			w.Header().Set("Location", "/next")
			w.WriteHeader(http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, "ok-body")
		}
	}))

	// 103 -> 200 compresses the final text/plain payload (using an interim-aware writer
	// because httptest.ResponseRecorder locks rw.Code to 103 and returns ErrBodyNotAllowed).
	req := httptest.NewRequest(http.MethodGet, "/early", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := &r283InterimWriter{hdr: make(http.Header)}
	gzHandler.ServeHTTP(rec, req)
	if len(rec.interims) != 1 || rec.interims[0] != http.StatusEarlyHints || rec.status != http.StatusOK {
		t.Fatalf("/early statuses = interims:%v final:%d, want [103] and 200", rec.interims, rec.status)
	}
	if rec.hdr.Get("Content-Encoding") != "gzip" {
		t.Fatalf("/early expected gzip encoding, got %q", rec.hdr.Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader(/early): %v", err)
	}
	unpacked, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(unpacked) != strings.Repeat("early-hints-body-", 16) {
		t.Fatalf("/early decoded body mismatch: err=%v len=%d", err, len(unpacked))
	}

	// Implicit Write sniffs text/plain -> compressed, PNG magic -> uncompressed.
	reqText := httptest.NewRequest(http.MethodGet, "/sniff-text", nil)
	reqText.Header.Set("Accept-Encoding", "gzip")
	recText := httptest.NewRecorder()
	gzHandler.ServeHTTP(recText, reqText)
	if recText.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("/sniff-text expected gzip encoding")
	}

	reqPNG := httptest.NewRequest(http.MethodGet, "/sniff-png", nil)
	reqPNG.Header.Set("Accept-Encoding", "gzip")
	recPNG := httptest.NewRecorder()
	gzHandler.ServeHTTP(recPNG, reqPNG)
	if recPNG.Header().Get("Content-Encoding") != "" {
		t.Fatalf("/sniff-png should not be gzipped, got %q", recPNG.Header().Get("Content-Encoding"))
	}

	// Bypass cases: HEAD, Range, /healthz, .png, /qr, pre-set br, 204, 304, 302.
	bypassPaths := []struct {
		method string
		path   string
		hdr    http.Header
	}{
		{http.MethodHead, "/plain", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/plain", http.Header{"Accept-Encoding": {"gzip"}, "Range": {"bytes=0-3"}}},
		{http.MethodGet, "/healthz", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/icon.png", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/api/rooms/ABCD/qr", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/preset-br", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/nocontent", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/notmod", http.Header{"Accept-Encoding": {"gzip"}}},
		{http.MethodGet, "/redir", http.Header{"Accept-Encoding": {"gzip"}}},
	}
	for _, tc := range bypassPaths {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header = tc.hdr.Clone()
		w := httptest.NewRecorder()
		gzHandler.ServeHTTP(w, r)
		if ce := w.Header().Get("Content-Encoding"); ce == "gzip" {
			t.Errorf("%s %s unexpectedly gzipped", tc.method, tc.path)
		}
	}

	// cacheControlMiddlewareWithHashes interim 103, immutable match, mismatch, traversal, 302/404/304.
	hashes := map[string]string{"app.js": "abc123def456"}
	ccHandler := cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/early.js":
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "ok")
		case "/miss.js":
			w.WriteHeader(http.StatusNotFound)
		case "/move.js":
			w.WriteHeader(http.StatusFound)
		case "/notmod.js":
			w.WriteHeader(http.StatusNotModified)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	ccCases := []struct {
		target string
		want   string
	}{
		{"/app.js?v=abc123def456", "public, max-age=31536000, immutable"},
		{"/app.js?v=wrong", "public, max-age=300, stale-while-revalidate=600"},
		{"/early.js", "public, max-age=300, stale-while-revalidate=600"},
		{"/miss.js", "no-store"},
		{"/move.js", "no-store"},
		{"/notmod.js", "public, max-age=300, stale-while-revalidate=600"},
		{"/a/../index.html", "no-store"},
		{"/host/room1", "no-store"},
		{"/api", "no-store"},
	}
	for _, tc := range ccCases {
		r := httptest.NewRequest(http.MethodGet, tc.target, nil)
		w := &r283InterimWriter{hdr: make(http.Header)}
		ccHandler.ServeHTTP(w, r)
		if got := w.Header().Get("Cache-Control"); got != tc.want {
			t.Errorf("Cache-Control(%q) = %q, want %q", tc.target, got, tc.want)
		}
		if tc.target == "/early.js" && (len(w.interims) != 1 || w.interims[0] != http.StatusEarlyHints || w.status != http.StatusOK) {
			t.Errorf("/early.js statuses = interims:%v final:%d, want [103] and 200", w.interims, w.status)
		}
	}
}

func TestServerHardenR283StaticAssetsIfNoneMatchAndRangeEdges(t *testing.T) {
	if ifNoneMatchHeaderMatches([]string{`"abc"`}, "") {
		t.Fatal("empty etag must never match")
	}
	if !ifNoneMatchHeaderMatches([]string{`"other"`, ` W/"abc123" `}, `"abc123"`) {
		t.Fatal("expected weak ETag across multiple header lines to match")
	}
	if ifNoneMatchHeaderMatches([]string{`w/"abc123"`}, `"abc123"`) {
		t.Fatal("lowercase w/ weak prefix must not match per RFC 9110")
	}
	if !ifNoneMatchHeaderMatches([]string{"*"}, `"anything"`) {
		t.Fatal("wildcard * should match non-empty etag")
	}

	raw := []byte(strings.Repeat("sheetquiz-static-content-", 12))
	fsys := fstest.MapFS{
		"bundle.js": &fstest.MapFile{Data: raw},
	}
	store := buildStaticAssetStore(nil, fsys)
	entry := store.files["bundle.js"]
	if entry == nil || len(entry.gz) == 0 {
		t.Fatal("expected gzipped static asset entry for bundle.js")
	}

	// nil store/entry -> 404.
	var nilStore *staticAssetStore
	recNil := httptest.NewRecorder()
	nilStore.handleIndex().ServeHTTP(recNil, httptest.NewRequest(http.MethodGet, "/", nil))
	if recNil.Code != http.StatusNotFound {
		t.Fatalf("nil store handleIndex code = %d, want 404", recNil.Code)
	}
	recNilEntry := httptest.NewRecorder()
	serveStaticEntry(recNilEntry, httptest.NewRequest(http.MethodGet, "/x", nil), "x", nil)
	if recNilEntry.Code != http.StatusNotFound {
		t.Fatalf("nil entry serveStaticEntry code = %d, want 404", recNilEntry.Code)
	}

	// 304 Not Modified with weak ETag + Vary header.
	req304 := httptest.NewRequest(http.MethodGet, "/bundle.js", nil)
	req304.Header.Add("If-None-Match", `"stale"`)
	req304.Header.Add("If-None-Match", "W/"+entry.etag)
	rec304 := httptest.NewRecorder()
	serveStaticEntry(rec304, req304, "bundle.js", entry)
	if rec304.Code != http.StatusNotModified || rec304.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body, got %d len=%d", rec304.Code, rec304.Body.Len())
	}
	if !headerContainsToken(rec304.Header().Values("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding on 304, got %v", rec304.Header().Values("Vary"))
	}

	// Range request serves uncompressed 206 Partial Content.
	reqRange := httptest.NewRequest(http.MethodGet, "/bundle.js", nil)
	reqRange.Header.Set("Range", "bytes=0-8")
	reqRange.Header.Set("Accept-Encoding", "gzip")
	recRange := httptest.NewRecorder()
	serveStaticEntry(recRange, reqRange, "bundle.js", entry)
	if recRange.Code != http.StatusPartialContent || recRange.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected uncompressed 206, got %d ce=%q", recRange.Code, recRange.Header().Get("Content-Encoding"))
	}
	if recRange.Body.String() != "sheetquiz" {
		t.Fatalf("partial body = %q, want sheetquiz", recRange.Body.String())
	}

	// HEAD with multiple Accept-Encoding headers returns gzip headers with empty body.
	reqHead := httptest.NewRequest(http.MethodHead, "/bundle.js", nil)
	reqHead.Header.Add("Accept-Encoding", "br")
	reqHead.Header.Add("Accept-Encoding", "gzip;q=0.8")
	recHead := httptest.NewRecorder()
	serveStaticEntry(recHead, reqHead, "bundle.js", entry)
	if recHead.Code != http.StatusOK || recHead.Header().Get("Content-Encoding") != "gzip" || recHead.Body.Len() != 0 {
		t.Fatalf("HEAD gzip mismatch: code=%d ce=%q len=%d", recHead.Code, recHead.Header().Get("Content-Encoding"), recHead.Body.Len())
	}
}

func TestServerHardenR283CSRFOriginClientIPAndWSSecurityHeaders(t *testing.T) {
	patterns := allowedOriginPatterns(
		"https://Quiz.Example.COM",
		"https://quiz.example.com",
		"*, *.example.com, https://Alt.Example.ORG:8443, host.example.net, ",
	)
	want := []string{"quiz.example.com", "alt.example.org:8443", "host.example.net"}
	if strings.Join(patterns, ",") != strings.Join(want, ",") {
		t.Fatalf("allowedOriginPatterns = %v, want %v", patterns, want)
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	guard := csrfOriginGuard([]string{"Allowed.Example.COM"}, okHandler)

	// Duplicate Origin headers rejected.
	rDup := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rDup.Header.Add("Origin", "https://allowed.example.com")
	rDup.Header.Add("Origin", "https://evil.example.com")
	wDup := httptest.NewRecorder()
	guard.ServeHTTP(wDup, rDup)
	if wDup.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin code = %d, want 403", wDup.Code)
	}

	// No Origin + Sec-Fetch-Site: cross-site rejected.
	rSFS := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rSFS.Header.Set("Sec-Fetch-Site", "cross-site")
	wSFS := httptest.NewRecorder()
	guard.ServeHTTP(wSFS, rSFS)
	if wSFS.Code != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site code = %d, want 403", wSFS.Code)
	}

	// HTTPS request rejects http:// Origin even if host matches.
	rDowngrade := httptest.NewRequest(http.MethodPost, "https://allowed.example.com/api/rooms", nil)
	rDowngrade.Host = "allowed.example.com"
	rDowngrade.Header.Set("Origin", "http://allowed.example.com")
	wDowngrade := httptest.NewRecorder()
	guard.ServeHTTP(wDowngrade, rDowngrade)
	if wDowngrade.Code != http.StatusForbidden {
		t.Fatalf("HTTPS downgrade Origin code = %d, want 403", wDowngrade.Code)
	}

	// Comma-separated X-Forwarded-Host from trusted loopback proxy is rejected.
	rMultiFwd := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rMultiFwd.RemoteAddr = "127.0.0.1:9000"
	rMultiFwd.Host = "internal.example"
	rMultiFwd.Header.Set("X-Forwarded-Host", "fwd.example.com, other.example.com")
	rMultiFwd.Header.Set("Origin", "https://fwd.example.com")
	wMultiFwd := httptest.NewRecorder()
	guard.ServeHTTP(wMultiFwd, rMultiFwd)
	if wMultiFwd.Code != http.StatusForbidden {
		t.Fatalf("multi X-Forwarded-Host code = %d, want 403", wMultiFwd.Code)
	}

	// Untrusted proxy ignores X-Forwarded-Host.
	rUntrusted := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rUntrusted.RemoteAddr = "203.0.113.42:5555"
	rUntrusted.Host = "real.example.com"
	rUntrusted.Header.Set("X-Forwarded-Host", "spoof.example.com")
	rUntrusted.Header.Set("Origin", "https://spoof.example.com")
	wUntrusted := httptest.NewRecorder()
	guard.ServeHTTP(wUntrusted, rUntrusted)
	if wUntrusted.Code != http.StatusForbidden {
		t.Fatalf("untrusted X-Forwarded-Host code = %d, want 403", wUntrusted.Code)
	}

	// Case-insensitive allowedHosts match succeeds.
	rOK := httptest.NewRequest(http.MethodPost, "https://api.example.com/api/rooms", nil)
	rOK.Header.Set("Origin", "https://ALLOWED.example.com")
	wOK := httptest.NewRecorder()
	guard.ServeHTTP(wOK, rOK)
	if wOK.Code != http.StatusOK {
		t.Fatalf("allowed origin code = %d, want 200", wOK.Code)
	}

	// clientIP edges.
	if got := clientIP(nil); got != "unknown" {
		t.Fatalf("clientIP(nil) = %q, want unknown", got)
	}
	rEmpty := httptest.NewRequest(http.MethodGet, "/", nil)
	rEmpty.RemoteAddr = ""
	if got := clientIP(rEmpty); got != "unknown" {
		t.Fatalf("clientIP(empty) = %q, want unknown", got)
	}
	rNoPortV6 := httptest.NewRequest(http.MethodGet, "/", nil)
	rNoPortV6.RemoteAddr = "2001:db8:abcd:1234:5678::9"
	if got := clientIP(rNoPortV6); got != "2001:db8:abcd:1234::" {
		t.Fatalf("clientIP(v6 no port) = %q, want 2001:db8:abcd:1234::", got)
	}
	rMultiXFF := httptest.NewRequest(http.MethodGet, "/", nil)
	rMultiXFF.RemoteAddr = "127.0.0.1:8080"
	rMultiXFF.Header.Add("X-Forwarded-For", "198.51.100.10, bad-ip")
	rMultiXFF.Header.Add("X-Forwarded-For", "100.64.0.9, 127.0.0.1, ::")
	if got := clientIP(rMultiXFF); got != "198.51.100.10" {
		t.Fatalf("clientIP(multi XFF) = %q, want 198.51.100.10", got)
	}
	rSpoofXFF := httptest.NewRequest(http.MethodGet, "/", nil)
	rSpoofXFF.RemoteAddr = "203.0.113.7:5000"
	rSpoofXFF.Header.Set("X-Forwarded-For", "198.51.100.99")
	if got := clientIP(rSpoofXFF); got != "203.0.113.7" {
		t.Fatalf("clientIP(untrusted XFF) = %q, want 203.0.113.7", got)
	}

	// wsSecurityHeadersWriter: pass through 101/103 without Cache-Control: no-store; inject on 403/Write.
	rec101 := httptest.NewRecorder()
	ws101 := &wsSecurityHeadersWriter{
		securityHeadersResponseWriter: &securityHeadersResponseWriter{ResponseWriter: rec101, csp: "default-src 'self'"},
	}
	ws101.WriteHeader(http.StatusEarlyHints)
	ws101.WriteHeader(http.StatusSwitchingProtocols)
	if rec101.Header().Get("Cache-Control") != "" {
		t.Fatalf("101/103 must not inject Cache-Control, got %q", rec101.Header().Get("Cache-Control"))
	}

	recRej := httptest.NewRecorder()
	wsRej := &wsSecurityHeadersWriter{
		securityHeadersResponseWriter: &securityHeadersResponseWriter{ResponseWriter: recRej, csp: "default-src 'self'", isHTTPS: true},
	}
	_, _ = wsRej.Write([]byte("forbidden"))
	if recRej.Header().Get("Cache-Control") != "no-store" || recRej.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("rejected WS write missing security headers: %v", recRej.Header())
	}
}

func TestServerHardenR283CreateRoomExportCSVAndRateLimiterEdges(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r283-server-session-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	createH := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.com")
	exportH := handleExportRoomCSV(hub, signer)

	// Non-integer default_time_sec in multipart returns 422.
	ct, body := r283Multipart(t, map[string]string{
		"title":            "Bad Time",
		"default_time_sec": "12.5",
	}, map[string][]byte{
		"questions": []byte("question,type,option_a,option_b,correct_option\nQ1,mcq,A,B,1\n"),
	})
	reqBadTime := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
	reqBadTime.Header.Set("Content-Type", ct)
	recBadTime := httptest.NewRecorder()
	createH.ServeHTTP(recBadTime, reqBadTime)
	if recBadTime.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad multipart default_time_sec code = %d, want 422", recBadTime.Code)
	}

	// synthesizeMetaCSV escapes quotes, commas, and newlines.
	metaCSV, err := synthesizeMetaCSV("Quiz, \"Alpha\"\nLine2", "fast", 25)
	if err != nil {
		t.Fatalf("synthesizeMetaCSV: %v", err)
	}
	recs, err := csv.NewReader(strings.NewReader(metaCSV)).ReadAll()
	if err != nil || len(recs) != 2 || recs[1][0] != "Quiz, \"Alpha\"\nLine2" || recs[1][1] != "25" || recs[1][2] != "fast" {
		t.Fatalf("synthesizeMetaCSV round-trip mismatch: err=%v recs=%v", err, recs)
	}

	// Multipart with practice_count=99 clamps to 2 and wait_for_read=true works.
	ctOK, bodyOK := r283Multipart(t, map[string]string{
		"title":          "Clamped Practice",
		"wait_for_read":  "true",
		"practice_count": "99",
	}, map[string][]byte{
		"questions": []byte("question,type,option_a,option_b,correct_option\nQ1,mcq,A,B,1\n"),
	})
	reqOK := httptest.NewRequest(http.MethodPost, "/api/rooms", bodyOK)
	reqOK.Header.Set("Content-Type", ctOK)
	recOK := httptest.NewRecorder()
	createH.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusCreated {
		t.Fatalf("multipart create code = %d body=%s", recOK.Code, recOK.Body.String())
	}
	var created struct {
		RoomCode      string `json:"room_code"`
		HostToken     string `json:"host_token"`
		QuestionCount int    `json:"question_count"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.QuestionCount != 3 {
		t.Fatalf("expected 1 + clamped 2 practice questions = 3, got %d", created.QuestionCount)
	}

	// JSON `csv` fallback and unsafe control-char google_access_token rejection.
	reqBadTok := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"sheet_url":"https://docs.google.com/spreadsheets/d/1234567890ABCDEFGHIJ/edit","google_access_token":"tok\nInjected"}`))
	reqBadTok.Header.Set("Content-Type", "application/json")
	recBadTok := httptest.NewRecorder()
	createH.ServeHTTP(recBadTok, reqBadTok)
	if recBadTok.Code != http.StatusUnauthorized {
		t.Fatalf("unsafe google_access_token code = %d, want 401", recBadTok.Code)
	}

	reqAlias := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"csv":"question,type,option_a,option_b,correct_option\nQ1,mcq,A,B,1\n"}`))
	reqAlias.Header.Set("Content-Type", "application/json")
	recAlias := httptest.NewRecorder()
	createH.ServeHTTP(recAlias, reqAlias)
	if recAlias.Code != http.StatusCreated {
		t.Fatalf("json csv alias code = %d body=%s", recAlias.Code, recAlias.Body.String())
	}

	// sanitizeCSVCell unicode/format prefixes and sanitizeFilenameCode edges.
	formulaCells := []string{
		"\u200b=1+1", "\u22121", "\uff1d2", "\uff0b3", "\uff0d4", "\uff205", "\uff5c6",
		"\ufe627", "\ufe638", "\ufe669", "\t=cmd", "\r=cmd", "\n=cmd", "\v=cmd", "\f=cmd",
	}
	for _, cell := range formulaCells {
		if got := sanitizeCSVCell(cell); !strings.HasPrefix(got, "'") {
			t.Errorf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", cell, got)
		}
	}
	if got := sanitizeFilenameCode("ab-cd/..\"!@#"); got != "ROOM" {
		t.Fatalf("sanitizeFilenameCode lowercase/punct = %q, want ROOM", got)
	}
	if got := sanitizeFilenameCode(strings.Repeat("A", 40)); len(got) != 32 {
		t.Fatalf("sanitizeFilenameCode len = %d, want 32", len(got))
	}

	// Export CSV auth statuses: 401 missing, 403 player cookie, 404 unknown room, 410 closed room.
	reqUnauth := httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	reqUnauth.SetPathValue("code", created.RoomCode)
	recUnauth := httptest.NewRecorder()
	exportH.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("export unauth code = %d, want 401", recUnauth.Code)
	}

	reqPlayer := httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	reqPlayer.SetPathValue("code", created.RoomCode)
	reqPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(created.RoomCode, "p1")})
	recPlayer := httptest.NewRecorder()
	exportH.ServeHTTP(recPlayer, reqPlayer)
	if recPlayer.Code != http.StatusForbidden {
		t.Fatalf("export player code = %d, want 403", recPlayer.Code)
	}

	reqMissing := httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZ/export.csv", nil)
	reqMissing.SetPathValue("code", "ZZZZ")
	reqMissing.Header.Set("Authorization", "Bearer "+signer.SignHost("ZZZZ"))
	recMissing := httptest.NewRecorder()
	exportH.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("export missing code = %d, want 404", recMissing.Code)
	}

	room, ok := hub.GetRoom(created.RoomCode)
	if !ok {
		t.Fatal("expected created room in hub")
	}
	room.Stop()
	<-room.Done()

	reqClosed := httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	reqClosed.SetPathValue("code", created.RoomCode)
	reqClosed.Header.Set("Authorization", "Bearer "+created.HostToken)
	recClosed := httptest.NewRecorder()
	exportH.ServeHTTP(recClosed, reqClosed)
	if recClosed.Code != http.StatusGone {
		t.Fatalf("export closed room code = %d, want 410", recClosed.Code)
	}

	// ipRateLimiter evicts LRU tail at capacity and prunes at most 64 stale entries per call.
	now := time.Unix(1_700_000_000, 0)
	lim := newIPRateLimiterWithCap(2, time.Minute, 3)
	lim.nowFn = func() time.Time { return now }
	if !lim.Allow("192.0.2.1") || !lim.Allow("192.0.2.2") || !lim.Allow("192.0.2.3") {
		t.Fatal("expected initial 3 buckets to be allowed")
	}
	// Touch 192.0.2.1 so 192.0.2.2 becomes the LRU tail.
	if !lim.Allow("192.0.2.1") {
		t.Fatal("expected second allow for 192.0.2.1")
	}
	if !lim.Allow("192.0.2.4") {
		t.Fatal("expected 192.0.2.4 to evict LRU tail and succeed")
	}
	if _, exists := lim.buckets["192.0.2.2"]; exists {
		t.Fatal("expected LRU tail 192.0.2.2 to be evicted")
	}
	if _, exists := lim.buckets["192.0.2.1"]; !exists {
		t.Fatal("expected recently used 192.0.2.1 to remain")
	}

	// Stale eviction cap (64 per call).
	staleLim := newIPRateLimiterWithCap(1, time.Minute, 100)
	staleLim.nowFn = func() time.Time { return now }
	for i := 0; i < 70; i++ {
		staleLim.Allow("198.51.100." + strconv.Itoa(i))
	}
	now = now.Add(defaultRateLimitStaleTTL + time.Second)
	staleLim.Allow("203.0.113.250")
	// 70 stale - 64 pruned + 1 new = 7 remaining.
	if got := len(staleLim.buckets); got != 7 {
		t.Fatalf("expected 7 buckets after bounded 64-entry stale prune, got %d", got)
	}
}

func TestServerHardenR283ConcurrentMiddlewareClientIPAndTrackerRace(t *testing.T) {
	lim := newIPRateLimiterWithCap(5, time.Minute, 32)
	limitVal := int32(4)
	tracker := &wsConnTracker{limit: &limitVal}
	store := buildStaticAssetStore([]byte("<!doctype html><title>r283</title>"), fstest.MapFS{
		"mod.js": &fstest.MapFile{Data: []byte(strings.Repeat("console.log(1);", 20))},
	})
	handler := csrfOriginGuard(
		[]string{"quiz.example.com"},
		cacheControlMiddlewareWithHashes(map[string]string{"mod.js": "deadbeef0001"},
			gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serveStaticEntry(w, r, "mod.js", store.files["mod.js"])
			})),
		),
	)

	var wg sync.WaitGroup
	var okCount atomic.Int64
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				req := httptest.NewRequest(http.MethodGet, "/mod.js?v=deadbeef0001", nil)
				req.RemoteAddr = "127.0.0.1:9000"
				req.Header.Set("Origin", "https://quiz.example.com")
				req.Header.Set("Accept-Encoding", "gzip")
				req.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa((id+i)%20))
				ip := clientIP(req)
				_ = lim.Allow(ip)

				if tracker.acquire() {
					tracker.release()
				}
				// Extra release must never drive active count negative.
				tracker.release()

				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				if rec.Code == http.StatusOK {
					okCount.Add(1)
				}
			}
		}(g)
	}
	wg.Wait()

	if tracker.active.Load() != 0 {
		t.Fatalf("tracker.active = %d, want 0", tracker.active.Load())
	}
	if okCount.Load() != 320 {
		t.Fatalf("okCount = %d, want 320", okCount.Load())
	}
	_ = context.Background()
}
