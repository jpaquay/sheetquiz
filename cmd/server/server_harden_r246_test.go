package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r246InterimFlushRecorder struct {
	header  http.Header
	interim []int
	status  int
	body    bytes.Buffer
	flushed int
}

func newR246Recorder() *r246InterimFlushRecorder {
	return &r246InterimFlushRecorder{header: make(http.Header)}
}

func (r *r246InterimFlushRecorder) Header() http.Header { return r.header }

func (r *r246InterimFlushRecorder) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.interim = append(r.interim, code)
		return
	}
	if r.status == 0 {
		r.status = code
	}
}

func (r *r246InterimFlushRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.body.Write(p)
}

func (r *r246InterimFlushRecorder) Flush() { r.flushed++ }

type r246HijackRecorder struct {
	*r246InterimFlushRecorder
	hijacked bool
}

func (r *r246HijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	r.hijacked = true
	return nil, nil, errors.New("r246 fake hijack")
}

func TestServerHardenR246ConfigCSPAssetsAndMiddleware(t *testing.T) {
	if got := validGAMeasurementID(" g-abc123 "); got != "G-ABC123" {
		t.Fatalf("expected G-ABC123, got %q", got)
	}
	if validGAMeasurementID("G-12345") != "" || validGAMeasurementID("G-123456789012345") != "" {
		t.Fatalf("expected out-of-range GA measurement IDs rejected")
	}
	if got := validGACookieDomain(" .Example.Test "); got != "example.test" {
		t.Fatalf("expected normalized domain, got %q", got)
	}
	if validGACookieDomain("localhost") != "" || validGACookieDomain("-bad.example.test") != "" {
		t.Fatalf("expected invalid GA cookie domains rejected")
	}

	if !isLocalHTTPMode("", "http://localhost:8080") {
		t.Fatalf("expected local http mode true")
	}
	if isLocalHTTPMode("http://localhost:8080", "HTTPS://quiz.example.test") {
		t.Fatalf("expected local http mode false when any base URL is https")
	}
	origins := allowedOriginPatterns(
		"https://Quiz.Example.Test/base",
		"https://host.example.test",
		"*, *.evil.test, https://QUIZ.example.test, extra.example.test:8443",
	)
	if len(origins) != 3 || origins[0] != "quiz.example.test" || origins[1] != "host.example.test" || origins[2] != "extra.example.test:8443" {
		t.Fatalf("unexpected origins: %v", origins)
	}

	if len(computeAssetHashes(nil)) != 0 {
		t.Fatalf("expected empty hashes for nil FS")
	}
	memFS := fstest.MapFS{
		"index.html": {Data: []byte(`<script src="./app.js"></script><link href="./style.css?v=keep">`)},
		"app.js":     {Data: []byte("console.log('r246');")},
		"style.css":  {Data: []byte("body { color: #000; }")},
	}
	hashes := computeAssetHashes(memFS)
	if len(hashes) != 2 || hashes["app.js"] == "" || hashes["style.css"] == "" {
		t.Fatalf("unexpected asset hashes: %v", hashes)
	}
	rewritten := rewriteAssetURLs(`<script src="./app.js"></script><script src="./app.js?v=keep"></script><script src="./missing.js"></script>`, hashes)
	want := `<script src="./app.js?v=` + hashes["app.js"] + `"></script><script src="./app.js?v=keep"></script><script src="./missing.js"></script>`
	if rewritten != want {
		t.Fatalf("rewriteAssetURLs mismatch:\n got: %s\nwant: %s", rewritten, want)
	}

	for _, ga := range []bool{false, true} {
		for _, picker := range []bool{false, true} {
			for _, ws := range []bool{false, true} {
				csp := buildContentSecurityPolicy(ga, picker, ws)
				if strings.Contains(csp, " ws:") != ws ||
					strings.Contains(csp, "googletagmanager.com") != ga ||
					strings.Contains(csp, "frame-src") != picker {
					t.Errorf("csp(ga=%v,picker=%v,ws=%v) mismatch: %s", ga, picker, ws, csp)
				}
			}
		}
	}

	hdr := make(http.Header)
	hdr.Add("X-Test", "first")
	hdr.Add("X-Test", "  second  ")
	hdr.Add("X-Test", "   ")
	setHeaderOnce(hdr, "X-Test", "fallback")
	if got := hdr.Values("X-Test"); len(got) != 1 || got[0] != "second" {
		t.Fatalf("expected single 'second', got %v", got)
	}
	hdr.Set("X-Blank", "   ")
	setHeaderOnce(hdr, "X-Blank", "")
	if _, exists := hdr["X-Blank"]; exists {
		t.Fatalf("expected blank header deleted when fallback empty")
	}

	secHandler := securityHeadersMiddleware("default-src 'self'", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/interim":
			w.WriteHeader(http.StatusEarlyHints)
			if len(w.Header().Values("Content-Security-Policy")) != 0 {
				t.Errorf("CSP must not be set on 103 interim response")
			}
			w.Header().Set("Strict-Transport-Security", "max-age=60")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write([]byte("ok"))
		case "/ws":
			if r.URL.Query().Get("reject") == "1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			if hj, ok := w.(http.Hijacker); ok {
				_, _, _ = hj.Hijack()
			}
			w.WriteHeader(http.StatusSwitchingProtocols)
		}
	}))

	recHTTP := newR246Recorder()
	secHandler.ServeHTTP(recHTTP, httptest.NewRequest(http.MethodGet, "http://example.test/interim", nil))
	if len(recHTTP.interim) != 1 || recHTTP.interim[0] != http.StatusEarlyHints || recHTTP.flushed != 1 {
		t.Fatalf("unexpected interim/flush state: %+v", recHTTP)
	}
	if recHTTP.Header().Get("Strict-Transport-Security") != "" || recHTTP.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected HTTP security headers: %+v", recHTTP.Header())
	}

	recWSReject := &r246HijackRecorder{r246InterimFlushRecorder: newR246Recorder()}
	wsReq := httptest.NewRequest(http.MethodGet, "http://example.test/ws?reject=1", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	wsReq.Header.Add("Connection", "keep-alive, Upgrade")
	secHandler.ServeHTTP(recWSReject, wsReq)
	if recWSReject.Header().Get("Cache-Control") != "no-store" || recWSReject.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected no-store + security headers on rejected WS, got %+v", recWSReject.Header())
	}

	recWSOK := &r246HijackRecorder{r246InterimFlushRecorder: newR246Recorder()}
	wsOKReq := httptest.NewRequest(http.MethodGet, "http://example.test/ws", nil)
	wsOKReq.Header.Set("Upgrade", "websocket")
	wsOKReq.Header.Add("Connection", "upgrade")
	secHandler.ServeHTTP(recWSOK, wsOKReq)
	if !recWSOK.hijacked || recWSOK.Header().Get("Cache-Control") != "" {
		t.Fatalf("unexpected WS upgrade state: hijacked=%v cc=%q", recWSOK.hijacked, recWSOK.Header().Get("Cache-Control"))
	}

	h2WS := httptest.NewRequest(http.MethodConnect, "/ws/voice", nil)
	h2WS.Proto = "websocket"
	if !isWebSocketRequest(h2WS) {
		t.Fatalf("expected HTTP/2 extended CONNECT /ws/voice recognized as WS")
	}
	notWS := httptest.NewRequest(http.MethodGet, "/other", nil)
	notWS.Header.Set("Upgrade", "websocket")
	notWS.Header.Set("Connection", "upgrade")
	if isWebSocketRequest(notWS) {
		t.Fatalf("non-ws path must not match isWebSocketRequest")
	}

	cc := cacheControlMiddlewareWithHashes(map[string]string{"app.js": "abc123"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("mode") {
		case "interim404":
			w.WriteHeader(http.StatusEarlyHints)
			w.WriteHeader(http.StatusNotFound)
		case "304":
			w.WriteHeader(http.StatusNotModified)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	for _, tc := range []struct {
		target string
		want   string
	}{
		{"/app.js?v=abc123", "public, max-age=31536000, immutable"},
		{"/app.js?v=abc123&mode=304", "public, max-age=31536000, immutable"},
		{"/app.js?v=abc123&mode=interim404", "no-store"},
		{"/./api/rooms", "no-store"},
	} {
		rr := newR246Recorder()
		cc.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, tc.target, nil))
		if rr.Header().Get("Cache-Control") != tc.want {
			t.Errorf("%s: Cache-Control = %q, want %q", tc.target, rr.Header().Get("Cache-Control"), tc.want)
		}
	}

	for hdrVal, wantAccept := range map[string]bool{
		"": false, "gzip": true, "GZIP;q=0.5": true, "gzip;q=0": false,
		"gzip;q=0.0": false, "gzip;q=NaN": false, "gzip;q=1.5": false,
		"gzip;q=bad": false, "br, gzip;q=1": true, "deflate, br": false,
	} {
		if got := acceptsGzip(hdrVal); got != wantAccept {
			t.Errorf("acceptsGzip(%q) = %v, want %v", hdrVal, got, wantAccept)
		}
	}

	gzH := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sniff":
			w.WriteHeader(http.StatusEarlyHints)
			_, _ = w.Write([]byte(strings.Repeat("plain text payload ", 20)))
		case "/pre":
			w.Header().Set("Content-Encoding", "br")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("already-encoded"))
		case "/bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{1, 2, 3, 4})
		}
	}))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				rec := newR246Recorder()
				req := httptest.NewRequest(http.MethodGet, "/sniff", nil)
				req.Header.Set("Accept-Encoding", "gzip")
				gzH.ServeHTTP(rec, req)
				if rec.Header().Get("Content-Encoding") != "gzip" {
					t.Errorf("expected gzip encoding on sniffed text")
					return
				}
				gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
				if err != nil {
					t.Errorf("gzip reader: %v", err)
					return
				}
				plain, err := io.ReadAll(gr)
				_ = gr.Close()
				if err != nil || !strings.HasPrefix(string(plain), "plain text payload") {
					t.Errorf("unexpected decompressed body: err=%v len=%d", err, len(plain))
					return
				}
			}
		}()
	}
	wg.Wait()

	for _, tc := range []struct {
		path string
		want string
	}{{"/pre", "br"}, {"/bin", ""}} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		gzH.ServeHTTP(rr, req)
		if rr.Header().Get("Content-Encoding") != tc.want {
			t.Errorf("%s: Content-Encoding = %q, want %q", tc.path, rr.Header().Get("Content-Encoding"), tc.want)
		}
	}
}

func TestServerHardenR246RateLimiterWSAndHelpers(t *testing.T) {
	now := time.Unix(1750000000, 0).UTC()
	lim := newIPRateLimiterWithCap(0, 0, 2)
	lim.nowFn = func() time.Time { return now }
	if !lim.Allow("ip-a") || !lim.Allow("ip-b") {
		t.Fatalf("expected initial allows for ip-a and ip-b")
	}
	now = now.Add(time.Minute)
	if !lim.Allow("ip-a") || !lim.Allow("ip-c") {
		t.Fatalf("expected ip-a refill and ip-c allowed")
	}
	lim.mu.Lock()
	_, hasA := lim.buckets["ip-a"]
	_, hasB := lim.buckets["ip-b"]
	_, hasC := lim.buckets["ip-c"]
	lim.mu.Unlock()
	if !hasA || hasB || !hasC {
		t.Fatalf("expected LRU eviction of ip-b, got a=%v b=%v c=%v", hasA, hasB, hasC)
	}
	now = now.Add(defaultRateLimitStaleTTL + time.Second)
	if !lim.Allow("ip-d") {
		t.Fatalf("expected ip-d allowed after stale TTL")
	}
	lim.mu.Lock()
	bucketCount := len(lim.buckets)
	lim.mu.Unlock()
	if bucketCount != 1 {
		t.Fatalf("expected stale buckets evicted leaving only ip-d, got %d", bucketCount)
	}

	if clientIP(nil) != "unknown" || normalizeRateLimitIP(nil) != "unknown" {
		t.Fatalf("expected unknown for nil request/IP")
	}
	if got := normalizeRateLimitIP(net.ParseIP("2001:db8:abcd:1234::99")); got != "2001:db8:abcd:1234::" {
		t.Fatalf("expected IPv6 /64 mask, got %q", got)
	}
	if got := normalizeRateLimitIP(net.ParseIP("::ffff:203.0.113.5")); got != "203.0.113.5" {
		t.Fatalf("expected IPv4-mapped IPv6 normalized, got %q", got)
	}
	if !isInternalProxyIP(net.ParseIP("100.64.1.2")) || isInternalProxyIP(net.ParseIP("198.51.100.9")) {
		t.Fatalf("unexpected isInternalProxyIP result")
	}
	rXFF := httptest.NewRequest(http.MethodGet, "/", nil)
	rXFF.RemoteAddr = "127.0.0.1:1234"
	rXFF.Header.Add("X-Forwarded-For", "198.51.100.1, bogus, 203.0.113.7")
	rXFF.Header.Add("X-Forwarded-For", "100.64.0.5, 169.254.1.1")
	if got := clientIP(rXFF); got != "203.0.113.7" {
		t.Fatalf("expected rightmost public XFF IP 203.0.113.7, got %q", got)
	}
	rXFF.RemoteAddr = "198.51.100.88:5555"
	if got := clientIP(rXFF); got != "198.51.100.88" {
		t.Fatalf("expected untrusted remote addr to ignore XFF, got %q", got)
	}

	redir := httptest.NewRecorder()
	handleHostTrailingSlashRedirect(redir, httptest.NewRequest(http.MethodGet, "/host/a/b?k=1", nil))
	if redir.Code != http.StatusMovedPermanently || redir.Header().Get("Location") != "../../host?k=1" {
		t.Fatalf("unexpected redirect: code=%d loc=%q", redir.Code, redir.Header().Get("Location"))
	}

	statRec := httptest.NewRecorder()
	requireStaticMethod(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).
		ServeHTTP(statRec, httptest.NewRequest(http.MethodPost, "/", nil))
	if statRec.Code != http.StatusMethodNotAllowed || statRec.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("unexpected static method response: %d %q", statRec.Code, statRec.Header().Get("Allow"))
	}
	badCTReq := httptest.NewRequest(http.MethodPost, "/", nil)
	badCTReq.Header.Set("Content-Type", "not a valid media type/;;")
	if _, ok := parseRequestMediaType(badCTReq); ok {
		t.Fatalf("expected malformed media type rejected")
	}

	if privateSheetAuthMessage(false, false) != "" ||
		privateSheetAuthMessage(true, true) == "" ||
		privateSheetAuthMessage(true, false) == "" ||
		privateSheetAuthMessage(false, true) == "" {
		t.Fatalf("unexpected privateSheetAuthMessage output")
	}

	for _, in := range []string{"=1+1", "+cmd", "-1", "@sum", "|pipe", "\tfoo", "\rfoo", "\nfoo", "\vfoo", "\ffoo", "\u200b=1", "\u22125", "\uff1d1", "\uff0b1", "\uff0d1", "\uff20a", "\uff5ca", "\ufe62a", "\ufe63a", "\ufe66a"} {
		if got := sanitizeCSVCell(in); !strings.HasPrefix(got, "'") {
			t.Errorf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", in, got)
		}
	}
	if sanitizeCSVCell("safe text") != "safe text" || sanitizeCSVCell("") != "" {
		t.Fatalf("safe CSV cells must remain unchanged")
	}
	if sanitizeFilenameCode("ab-12_!!") != "12" || sanitizeFilenameCode("!!!") != "ROOM" || len(sanitizeFilenameCode(strings.Repeat("A", 40))) != 32 {
		t.Fatalf("unexpected sanitizeFilenameCode output")
	}

	if _, ok := decodeWSInbound([]byte(`{bad`)); ok {
		t.Fatalf("expected invalid JSON rejected")
	}
	if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":1}`)); ok {
		t.Fatalf("expected PLAYER_ANSWER without question_index rejected")
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2}`)); !ok || msg.Choice != -1 || msg.QuestionIndex != 2 {
		t.Fatalf("expected omitted choice mapped to -1, got (%+v,%v)", msg, ok)
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":0}`)); !ok || msg.Choice != 0 {
		t.Fatalf("expected explicit choice 0 preserved, got (%+v,%v)", msg, ok)
	}

	signer, err := auth.NewSigner("r246-server-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("RM24")
	playerTok := signer.SignPlayer("RM24", "p-1")
	wsReq := httptest.NewRequest(http.MethodGet, "/ws?room=RM24&role=host&token=invalid", nil)
	wsReq.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if _, _, ok := authenticateWS(wsReq, signer, "RM24"); ok {
		t.Fatalf("explicit invalid token must fail closed")
	}
	wsBadRole := httptest.NewRequest(http.MethodGet, "/ws?room=RM24&role=admin", nil)
	wsBadRole.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if _, _, ok := authenticateWS(wsBadRole, signer, "RM24"); ok {
		t.Fatalf("unknown role hint must fail closed")
	}
	wsPlayerOnly := httptest.NewRequest(http.MethodGet, "/ws?room=RM24&role=player", nil)
	wsPlayerOnly.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if _, _, ok := authenticateWS(wsPlayerOnly, signer, "RM24"); ok {
		t.Fatalf("role=player must ignore host cookie")
	}
	authHostReq := httptest.NewRequest(http.MethodGet, "/", nil)
	authHostReq.Header.Set("Authorization", "Bearer bad-tok")
	authHostReq.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if status, ok := authenticateHostRequest(authHostReq, signer, "RM24"); !ok || status != http.StatusOK {
		t.Fatalf("expected fallback to valid host cookie, got %d %v", status, ok)
	}
	authPlayerReq := httptest.NewRequest(http.MethodGet, "/", nil)
	authPlayerReq.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if status, ok := authenticateHostRequest(authPlayerReq, signer, "RM24"); ok || status != http.StatusForbidden {
		t.Fatalf("expected 403 for player-only request, got %d %v", status, ok)
	}

	var limit int32 = 3
	tracker := &wsConnTracker{limit: &limit}
	tracker.release()
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if tracker.acquire() {
					if tracker.active.Load() > 3 {
						t.Errorf("active exceeded limit: %d", tracker.active.Load())
					}
					tracker.release()
				}
			}
		}()
	}
	wg.Wait()
	if tracker.active.Load() != 0 {
		t.Fatalf("expected tracker active 0, got %d", tracker.active.Load())
	}

	for _, tc := range []struct {
		err        error
		wantStatus int
	}{
		{sheets.ErrCSVTooLarge, http.StatusRequestEntityTooLarge},
		{sheets.ErrOAuthTokenExpired, http.StatusUnauthorized},
		{sheets.ErrSheetForbidden, http.StatusUnprocessableEntity},
		{sheets.ErrPublicSheetAuthGate, http.StatusUnprocessableEntity},
		{context.DeadlineExceeded, http.StatusBadGateway},
		{context.Canceled, http.StatusBadGateway},
		{&url.Error{Op: "Get", URL: "https://example.test", Err: errors.New("boom")}, http.StatusBadGateway},
		{errors.New("bad schema"), http.StatusUnprocessableEntity},
	} {
		if status, _ := classifySheetLoadError(tc.err); status != tc.wantStatus {
			t.Errorf("classifySheetLoadError(%v) = %d, want %d", tc.err, status, tc.wantStatus)
		}
	}
	for _, e := range []error{
		auth.ErrIAPMissingHeader, auth.ErrIAPUnauthorized, auth.ErrIAPInvalidToken,
		auth.ErrIAPUnknownKey, auth.ErrIAPInvalidAudience, auth.ErrIAPInvalidProxyAuth,
		errors.New("internal detail"),
	} {
		if msg := safeIAPErrorMessage(e); msg == "" || msg == "internal detail" {
			t.Errorf("unexpected safeIAPErrorMessage(%v) = %q", e, msg)
		}
	}
}

func TestServerHardenR246HostProxyStripsSpoofedHeadersAndSignsSingleIAP(t *testing.T) {
	var seenHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxied"))
	}))
	defer upstream.Close()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream url: %v", err)
	}
	proxySecret := []byte("r246-proxy-hmac-secret")
	handler := newHostProxyHandlerWithTransport(target, nil, proxySecret, http.DefaultTransport.(*http.Transport).Clone())

	req := httptest.NewRequest(http.MethodGet, "http://host.example.test/api/test", nil)
	req.RemoteAddr = "127.0.0.1:4321"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-SheetQuiz-Spoof", "evil")
	req.Header.Set(auth.ProxyIAPAssertionHeader, "forged.jwt")
	req.Header.Set(auth.ProxyAuthHeader, "forged.sig")
	req.Header.Set(auth.IAPAssertionHeader, "real.iap.jwt")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || seenHeaders.Get("X-SheetQuiz-Spoof") != "" || seenHeaders.Get(auth.ProxyIAPAssertionHeader) != "real.iap.jwt" {
		t.Fatalf("unexpected proxied response/headers: code=%d headers=%v", rec.Code, seenHeaders)
	}
	if !auth.VerifyProxyAssertion(proxySecret, "real.iap.jwt", seenHeaders.Get(auth.ProxyAuthHeader), time.Now().UTC()) {
		t.Fatalf("expected valid HMAC proxy attestation")
	}
	if seenHeaders.Get("X-Forwarded-Proto") != "https" || seenHeaders.Get("X-Forwarded-Host") != "host.example.test" {
		t.Fatalf("unexpected forwarded headers: proto=%q host=%q", seenHeaders.Get("X-Forwarded-Proto"), seenHeaders.Get("X-Forwarded-Host"))
	}

	reqDup := httptest.NewRequest(http.MethodGet, "http://host.example.test/api/test", nil)
	reqDup.Header.Add(auth.IAPAssertionHeader, "one.jwt")
	reqDup.Header.Add(auth.IAPAssertionHeader, "two.jwt")
	handler.ServeHTTP(httptest.NewRecorder(), reqDup)
	if seenHeaders.Get(auth.ProxyIAPAssertionHeader) != "" || seenHeaders.Get(auth.ProxyAuthHeader) != "" {
		t.Fatalf("multiple IAP headers must not be attested")
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	xb, yb := make([]byte, 32), make([]byte, 32)
	priv.X.FillBytes(xb)
	priv.Y.FillBytes(yb)
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kid": "k1", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
				"x": base64.RawURLEncoding.EncodeToString(xb), "y": base64.RawURLEncoding.EncodeToString(yb),
			}},
		})
	}))
	defer jwkSrv.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{
		Required: true, Audience: "/projects/1/apps/a",
		AdminEmails: map[string]struct{}{"admin-a@example.test": {}}, JWKURL: jwkSrv.URL,
	})
	hb, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": "k1"})
	cb, _ := json.Marshal(map[string]any{
		"iss": "https://cloud.google.com/iap", "aud": "/projects/1/apps/a",
		"sub": "s1", "email": "viewer@example.test",
		"iat": time.Now().Unix() - 5, "exp": time.Now().Unix() + 60,
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(unsigned))
	rInt, sInt, _ := ecdsa.Sign(rand.Reader, priv, sum[:])
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	nonAdminJWT := unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)

	authMeRec := httptest.NewRecorder()
	authMeReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	authMeReq.Header.Set(auth.IAPAssertionHeader, nonAdminJWT)
	handleAuthMe(iap, nil, pickerConfig{ClientID: "c", APIKey: "k", AppID: "a"}, "https://host.example.test")(authMeRec, authMeReq)
	var me map[string]any
	if err := json.Unmarshal(authMeRec.Body.Bytes(), &me); err != nil {
		t.Fatalf("decode auth/me: %v", err)
	}
	if me["authenticated"] != true || me["is_admin"] != false || me["picker_configured"] != false {
		t.Fatalf("unexpected non-admin auth/me response: %v", me)
	}
	if _, hasKey := me["picker_api_key"]; hasKey {
		t.Fatalf("non-admin must never receive picker_api_key")
	}

	for _, fn := range []http.HandlerFunc{handleHealth, handleSecurityTxt, handleRobotsTxt} {
		rr := httptest.NewRecorder()
		fn(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		if rr.Code != http.StatusOK || rr.Body.Len() == 0 {
			t.Fatalf("unexpected static handler response: %d", rr.Code)
		}
	}
}
