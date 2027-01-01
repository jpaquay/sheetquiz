package main

import (
	"context"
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

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestR73DuplicateOriginAndSecFetchSiteAndHTTPSDowngrade(t *testing.T) {
	origins := []string{"quiz.example.test"}

	// Duplicate Origin header lines must fail closed in isAllowedWSOrigin.
	for _, tc := range []struct {
		name string
		vals []string
	}{
		{"empty then evil", []string{"", "https://evil.example.test"}},
		{"valid then evil", []string{"https://quiz.example.test", "https://evil.example.test"}},
		{"two valid", []string{"https://quiz.example.test", "https://quiz.example.test"}},
	} {
		t.Run("ws_dup_"+tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
			req.Host = "quiz.example.test"
			for _, v := range tc.vals {
				req.Header.Add("Origin", v)
			}
			if isAllowedWSOrigin(req, origins) {
				t.Fatalf("isAllowedWSOrigin allowed duplicate Origin headers %v", tc.vals)
			}
		})
	}

	// Cross-scheme http:// Origin hitting HTTPS request must be rejected.
	downgradeWS := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
	downgradeWS.Host = "quiz.example.test"
	downgradeWS.RemoteAddr = "127.0.0.1:4444"
	downgradeWS.Header.Set("X-Forwarded-Proto", "https")
	downgradeWS.Header.Set("Origin", "http://quiz.example.test")
	if isAllowedWSOrigin(downgradeWS, origins) {
		t.Fatal("isAllowedWSOrigin must reject http:// origin on HTTPS request")
	}
	if isTrustedOriginHost(downgradeWS, "http://quiz.example.test", origins) {
		t.Fatal("isTrustedOriginHost must reject http:// origin on HTTPS request")
	}
	downgradeWS.Header.Set("Origin", "https://quiz.example.test")
	if !isAllowedWSOrigin(downgradeWS, origins) {
		t.Fatal("isAllowedWSOrigin should accept https:// origin on HTTPS request")
	}
	if !isTrustedOriginHost(downgradeWS, "https://quiz.example.test", origins) {
		t.Fatal("isTrustedOriginHost should accept https:// origin on HTTPS request")
	}

	// parseOrigin preserves scheme and host consistently with parseOriginHost.
	scheme, host, ok := parseOrigin("HTTPS://QUIZ.EXAMPLE.TEST:8443")
	if !ok || scheme != "https" || host != "quiz.example.test:8443" {
		t.Fatalf("parseOrigin unexpected result: (%q, %q, %v)", scheme, host, ok)
	}
	if gotHost, gotOK := parseOriginHost("HTTPS://QUIZ.EXAMPLE.TEST:8443"); !gotOK || gotHost != host {
		t.Fatalf("parseOriginHost mismatch: (%q, %v)", gotHost, gotOK)
	}

	// csrfOriginGuard rejects duplicate Origin and multi-line Sec-Fetch-Site: cross-site.
	guarded := csrfOriginGuard(origins, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	dupOriginReq := httptest.NewRequest(http.MethodPost, "http://quiz.example.test/api/rooms", nil)
	dupOriginReq.Host = "quiz.example.test"
	dupOriginReq.Header.Add("Origin", "https://quiz.example.test")
	dupOriginReq.Header.Add("Origin", "https://evil.example.test")
	dupRec := httptest.NewRecorder()
	guarded.ServeHTTP(dupRec, dupOriginReq)
	if dupRec.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin status = %d, want 403", dupRec.Code)
	}

	dupEmptyReq := httptest.NewRequest(http.MethodPost, "http://quiz.example.test/api/rooms", nil)
	dupEmptyReq.Host = "quiz.example.test"
	dupEmptyReq.Header.Add("Origin", "")
	dupEmptyReq.Header.Add("Origin", "https://evil.example.test")
	dupEmptyRec := httptest.NewRecorder()
	guarded.ServeHTTP(dupEmptyRec, dupEmptyReq)
	if dupEmptyRec.Code != http.StatusForbidden {
		t.Fatalf("empty+evil duplicate Origin status = %d, want 403", dupEmptyRec.Code)
	}

	dupSFSReq := httptest.NewRequest(http.MethodPost, "http://quiz.example.test/api/rooms", nil)
	dupSFSReq.Host = "quiz.example.test"
	dupSFSReq.Header.Add("Sec-Fetch-Site", "same-origin")
	dupSFSReq.Header.Add("Sec-Fetch-Site", "cross-site")
	dupSFSRec := httptest.NewRecorder()
	guarded.ServeHTTP(dupSFSRec, dupSFSReq)
	if dupSFSRec.Code != http.StatusForbidden {
		t.Fatalf("multi-line Sec-Fetch-Site cross-site status = %d, want 403", dupSFSRec.Code)
	}
}

func TestR73RejectedWSUpgradeSecurityHeadersAndNoStore(t *testing.T) {
	signer, err := auth.NewSigner("r73-ws-headers-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.test", "", "")
	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.test", "", origins, "", ""))
	defer srv.Close()

	// Rejected WS upgrade requests (403 bad origin, 404 missing room, 401 bad token)
	// must include full security headers and Cache-Control: no-store.
	cases := []struct {
		name       string
		query      string
		origin     string
		proto      string
		wantStatus int
	}{
		{"bad origin", "?room=" + room.Code, "https://evil.example.test", "https", http.StatusForbidden},
		{"missing room", "?room=NOPE99", "https://quiz.example.test", "https", http.StatusNotFound},
		{"unauthorized", "?room=" + room.Code + "&token=bad", "https://quiz.example.test", "https", http.StatusUnauthorized},
		{"http downgrade rejected", "?room=" + room.Code, "http://quiz.example.test", "https", http.StatusForbidden},
		{"plain http strips hsts", "?room=NOPE99", "", "http", http.StatusNotFound},
	}

	requiredHeaders := []string{
		"X-Content-Type-Options",
		"X-Frame-Options",
		"Referrer-Policy",
		"Cross-Origin-Opener-Policy",
		"Cross-Origin-Resource-Policy",
		"Permissions-Policy",
		"Content-Security-Policy",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/ws"+tc.query, nil)
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Connection", "keep-alive, Upgrade")
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if tc.proto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.proto)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET /ws%s: %v", tc.query, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			for _, hdr := range requiredHeaders {
				if vals := resp.Header.Values(hdr); len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
					t.Fatalf("header %s = %v, want single non-empty value", hdr, vals)
				}
			}
			if tc.proto == "https" {
				if got := resp.Header.Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains; preload" {
					t.Fatalf("HSTS on HTTPS rejected WS = %q", got)
				}
			} else if got := resp.Header.Get("Strict-Transport-Security"); got != "" {
				t.Fatalf("HSTS leaked on plain HTTP rejected WS = %q", got)
			}
		})
	}

	// Non-hijack ResponseRecorder branch in securityHeadersMiddleware handles 103, 101, and direct Write.
	csp := "default-src 'self'"
	wsReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
	wsReq.Header.Set("Upgrade", "websocket")
	wsReq.Header.Set("Connection", "upgrade")

	rec101 := newR49RecordingWriter()
	securityHeadersMiddleware(csp, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusSwitchingProtocols)
	})).ServeHTTP(rec101, wsReq)
	if len(rec101.statuses) != 2 || rec101.statuses[0] != http.StatusEarlyHints || rec101.statuses[1] != http.StatusSwitchingProtocols {
		t.Fatalf("101 statuses = %v, want [103 101]", rec101.statuses)
	}
	if rec101.Header().Get("Content-Security-Policy") != "" {
		t.Fatalf("101 upgrade must not inject CSP header: %q", rec101.Header().Get("Content-Security-Policy"))
	}

	recWrite := httptest.NewRecorder()
	securityHeadersMiddleware(csp, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("denied"))
	})).ServeHTTP(recWrite, wsReq)
	if recWrite.Header().Get("Content-Security-Policy") != csp || recWrite.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("direct Write on rejected WS missing headers: %v", recWrite.Header())
	}

	// Valid WebSocket upgrade still hijacks cleanly through securityHeadersMiddleware.
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	hostTok := signer.SignHost(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(hostTok), &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://quiz.example.test"}},
	})
	if err != nil {
		t.Fatalf("valid websocket.Dial failed: %v (resp=%v)", err, resp)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")

	// Concurrent rejected WS upgrades under -race.
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/ws?room=NOPE99", nil)
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Connection", "upgrade")
			if idx%2 == 0 {
				req.Header.Set("Origin", "https://evil.example.test")
			}
			r, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("concurrent rejected WS[%d]: %v", idx, err)
				return
			}
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			if r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("concurrent rejected WS[%d] missing headers: %v", idx, r.Header)
			}
		}(i)
	}
	wg.Wait()
}

func TestR73CacheControlHostSubpathsWSAndRedirects(t *testing.T) {
	hashes := map[string]string{"styles.css": "abcdef123456"}
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	cc := cacheControlMiddlewareWithHashes(hashes, okHandler)

	for _, p := range []string{
		"/host/sub.js",
		"/host/a/b.css?v=abcdef123456",
		"/./host/foo.js",
		"/ws",
		"/ws/voice",
	} {
		rec := httptest.NewRecorder()
		cc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control(%s) = %q, want no-store", p, got)
		}
	}

	// 3xx redirects (except 304) on asset paths must get no-store.
	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect,
	} {
		rec := httptest.NewRecorder()
		h := cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/styles.css?v=abcdef123456", nil))
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("Cache-Control on %d asset redirect = %q, want no-store", status, got)
		}
	}

	// 304 Not Modified on hashed asset retains immutable Cache-Control.
	rec304 := httptest.NewRecorder()
	h304 := cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	h304.ServeHTTP(rec304, httptest.NewRequest(http.MethodGet, "/styles.css?v=abcdef123456", nil))
	if got := rec304.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control on 304 hashed asset = %q, want immutable", got)
	}

	// End-to-end /host/sub.js redirect through buildAppHandler returns 301 + no-store.
	signer, err := auth.NewSigner("r73-cache-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	app := buildAppHandler(http.NewServeMux(), hub, signer, auth.NewIAPVerifier(auth.IAPConfig{}), nil, nil, "https://quiz.example.test", "", []string{"quiz.example.test"}, "", "")
	redirRec := httptest.NewRecorder()
	app.ServeHTTP(redirRec, httptest.NewRequest(http.MethodGet, "https://quiz.example.test/host/sub.js", nil))
	if redirRec.Code != http.StatusMovedPermanently || redirRec.Header().Get("Location") != "../host" || redirRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("/host/sub.js = (code=%d loc=%q cc=%q), want (301 ../host no-store)",
			redirRec.Code, redirRec.Header().Get("Location"), redirRec.Header().Get("Cache-Control"))
	}
}

func TestR73StaticETagPrecedenceMultiHeaderAndAcceptsGzip(t *testing.T) {
	jsPayload := []byte(strings.Repeat("console.log('r73-static-cache');\n", 16))
	store := buildStaticAssetStore([]byte("<!DOCTYPE html><html></html>"), fstest.MapFS{
		"app.js": {Data: jsPayload},
	})
	entry := store.files["app.js"]
	if entry == nil || entry.etag == "" || len(entry.gz) == 0 {
		t.Fatal("expected compressed app.js entry with ETag")
	}

	// Multiple If-None-Match header lines + Range: If-None-Match takes precedence (304).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Add("If-None-Match", `"stale-etag"`)
	req.Header.Add("If-None-Match", "W/"+entry.etag)
	req.Header.Set("Range", "bytes=0-5")
	serveStaticEntry(rec, req, "app.js", entry)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match + Range status = %d, want 304", rec.Code)
	}
	if !headerContainsToken(rec.Header().Values("Vary"), "accept-encoding") {
		t.Fatalf("304 response missing Vary: Accept-Encoding: %v", rec.Header().Values("Vary"))
	}

	// Multiple Accept-Encoding header lines: second header offers gzip.
	recAE := httptest.NewRecorder()
	reqAE := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqAE.Header.Add("Accept-Encoding", "br")
	reqAE.Header.Add("Accept-Encoding", "gzip")
	serveStaticEntry(recAE, reqAE, "app.js", entry)
	if recAE.Code != http.StatusOK || recAE.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("multi-line Accept-Encoding = (%d, ce=%q), want (200, gzip)", recAE.Code, recAE.Header().Get("Content-Encoding"))
	}

	// Strict q-value validation in acceptsGzip.
	for _, tc := range []struct {
		hdr  string
		want bool
	}{
		{"gzip;q=-0.5", false},
		{"gzip;q=NaN", false},
		{"gzip;q=1.5", false},
		{"gzip;q=invalid", false},
		{"gzip;q=0.0, gzip;q=0.8", true},
		{"gzip;q=1.0", true},
	} {
		if got := acceptsGzip(tc.hdr); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
		}
	}
}

func TestR73WSMsgRateLimiterClockSkewAndProxyMultiIAP(t *testing.T) {
	now := time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)
	lim := newWSMsgRateLimiter(false)
	lim.nowFn = func() time.Time { return now }
	lim.lastSeen = now
	lim.tokens = 1

	if !lim.allow() {
		t.Fatal("expected single available token allowed")
	}
	if lim.allow() {
		t.Fatal("expected exhausted limiter rejected")
	}

	// Step clock backwards; lastSeen must not regress and tokens must not refill.
	origLastSeen := lim.lastSeen
	now = now.Add(-10 * time.Second)
	if lim.allow() {
		t.Fatal("backward clock skew must not refill WS limiter tokens")
	}
	if !lim.lastSeen.Equal(origLastSeen) {
		t.Fatalf("lastSeen regressed from %v to %v", origLastSeen, lim.lastSeen)
	}

	// Advance +100ms past original timestamp (15/s -> +1.5 tokens >= 1).
	now = origLastSeen.Add(100 * time.Millisecond)
	if !lim.allow() {
		t.Fatal("expected token refill after advancing forward")
	}

	// Host proxy must not sign/forward ambiguous multi-line IAP assertion headers.
	var sawProxyAuth, sawProxyIAP string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		sawProxyIAP = r.Header.Get(auth.ProxyIAPAssertionHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	targetURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	proxy := newHostProxyHandler(targetURL, nil, []byte("0123456789abcdef0123456789abcdef"))

	multiReq := httptest.NewRequest(http.MethodGet, "http://proxy.example.test/", nil)
	multiReq.Header.Add(auth.IAPAssertionHeader, "jwt-first")
	multiReq.Header.Add(auth.IAPAssertionHeader, "jwt-second")
	multiRec := httptest.NewRecorder()
	proxy.ServeHTTP(multiRec, multiReq)
	if multiRec.Code != http.StatusOK {
		t.Fatalf("proxy multi-IAP status = %d, want 200", multiRec.Code)
	}
	if sawProxyAuth != "" || sawProxyIAP != "" {
		t.Fatalf("proxy forwarded multi-line IAP assertion: auth=%q iap=%q", sawProxyAuth, sawProxyIAP)
	}

	singleReq := httptest.NewRequest(http.MethodGet, "http://proxy.example.test/", nil)
	singleReq.Header.Add(auth.IAPAssertionHeader, "jwt-only")
	singleRec := httptest.NewRecorder()
	proxy.ServeHTTP(singleRec, singleReq)
	if singleRec.Code != http.StatusOK || sawProxyIAP != "jwt-only" || sawProxyAuth == "" {
		t.Fatalf("proxy single-IAP failed: code=%d iap=%q authSet=%v", singleRec.Code, sawProxyIAP, sawProxyAuth != "")
	}
}

func TestR73GracefulShutdownDrainsInFlightHTTPAndRejectedWS(t *testing.T) {
	signer, err := auth.NewSigner("r73-shutdown-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	inFlightStarted := make(chan struct{})
	releaseInFlight := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, _ *http.Request) {
		close(inFlightStarted)
		<-releaseInFlight
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("drained"))
	})
	handler := buildAppHandler(mux, hub, signer, auth.NewIAPVerifier(auth.IAPConfig{}), nil, nil, "https://quiz.example.test", "", []string{"quiz.example.test"}, "", "")

	// Ensure production CSP omits ws: when allowInsecureWS=false.
	prodCSP := buildContentSecurityPolicy(false, false, false)
	if strings.Contains(prodCSP, " ws:") {
		t.Fatalf("prod CSP unexpectedly allowed ws:: %q", prodCSP)
	}
	devCSP := buildContentSecurityPolicy(false, false, true)
	if !strings.Contains(devCSP, " ws:") {
		t.Fatalf("dev CSP missing ws:: %q", devCSP)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	srv := newHTTPServer(ln.Addr().String(), handler)
	srv.BaseContext = func(net.Listener) context.Context { return baseCtx }

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- srv.Serve(ln)
	}()

	// Open an active WS connection.
	wsCtx, wsCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wsCancel()
	wsURL := "ws://" + ln.Addr().String() + "/ws?room=" + url.QueryEscape(room.Code) + "&token=" + url.QueryEscape(signer.SignHost(room.Code))
	conn, _, err := websocket.Dial(wsCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://quiz.example.test"}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}

	// Start an in-flight slow HTTP request.
	slowDone := make(chan *http.Response, 1)
	slowErr := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			slowErr <- err
			return
		}
		slowDone <- resp
	}()
	<-inFlightStarted

	// Initiate shutdown, then release the slow handler while Shutdown is draining.
	shutdownDone := make(chan error, 1)
	go func() {
		baseCancel()
		hub.Close()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		shutdownDone <- srv.Shutdown(sCtx)
	}()
	time.Sleep(25 * time.Millisecond)
	close(releaseInFlight)

	select {
	case err := <-slowErr:
		t.Fatalf("in-flight /slow failed during drain: %v", err)
	case resp := <-slowDone:
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "drained" {
			t.Fatalf("in-flight /slow = (%d, %q), want (200, drained)", resp.StatusCode, string(body))
		}
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("in-flight /slow missing security headers: %v", resp.Header)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight /slow")
	}

	if err := <-shutdownDone; err != nil {
		t.Fatalf("srv.Shutdown: %v", err)
	}
	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("srv.Serve err = %v, want http.ErrServerClosed", err)
	}

	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	closed := false
	for i := 0; i < 10; i++ {
		if _, _, err := conn.Read(readCtx); err != nil {
			closed = true
			break
		}
	}
	if !closed {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected WS connection to close after hub/server shutdown")
	}
	_ = conn.CloseNow()
}
