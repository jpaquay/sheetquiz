package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

type r265InterimWriter struct {
	*httptest.ResponseRecorder
	interimStatuses []int
}

func (w *r265InterimWriter) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		w.interimStatuses = append(w.interimStatuses, status)
		return
	}
	w.ResponseRecorder.WriteHeader(status)
}

func TestServerHardenR265ProxyHeaderStrippingAndHTTP11ALPN(t *testing.T) {
	t.Parallel()

	target, err := url.Parse("https://upstream.example.test:8443")
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	var gotProto, gotHost, gotProxyAuth, gotProxyJWT string
	var gotSheetQuizHeaders int

	baseTr := &http.Transport{
		TLSClientConfig: &tls.Config{
			NextProtos: []string{"h2", "http/1.1"},
			MinVersion: tls.VersionTLS12,
		},
	}

	proxySecret := []byte("r265-proxy-shared-secret-32bytes")
	handler := newHostProxyHandlerWithTransport(target, nil, proxySecret, baseTr)
	if handler == nil {
		t.Fatal("expected non-nil proxy handler")
	}

	// Verify multi-level trailing-slash redirect stays relative (no open redirect).
	recRedir := httptest.NewRecorder()
	reqRedir := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/host/a/b/c?tab=1", nil)
	handleHostTrailingSlashRedirect(recRedir, reqRedir)
	if recRedir.Code != http.StatusMovedPermanently {
		t.Fatalf("redirect status = %d, want 301", recRedir.Code)
	}
	if loc := recRedir.Header().Get("Location"); loc != "../../../host?tab=1" {
		t.Fatalf("Location = %q, want ../../../host?tab=1", loc)
	}

	// Verify upstream proxy transport enforces HTTP/1.1 ALPN and strips spoofed X-SheetQuiz-* headers.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotProto = r.Header.Get("X-Forwarded-Proto")
		gotHost = r.Header.Get("X-Forwarded-Host")
		gotProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		gotProxyJWT = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotSheetQuizHeaders = 0
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
				gotSheetQuizHeaders++
			}
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	upURL, _ := url.Parse(upstream.URL)
	trClone := baseTr.Clone()
	trClone.Proxy = nil

	h := newHostProxyHandlerWithTransport(upURL, nil, proxySecret, trClone)

	// 1) Multi-value X-Goog-IAP-JWT-Assertion must NOT produce proxy attestation headers.
	reqMulti := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/auth/me", nil)
	reqMulti.RemoteAddr = "127.0.0.1:4444"
	reqMulti.Host = "quiz.example.test"
	reqMulti.Header.Set("X-Forwarded-Proto", "https")
	reqMulti.Header.Set("X-Forwarded-Host", "evil.example.test")
	reqMulti.Header.Add("X-SheetQuiz-Proxy-Auth", "spoofed-auth")
	reqMulti.Header.Add("x-sheetquiz-iap-assertion", "spoofed-jwt")
	reqMulti.Header.Add("X-SheetQuiz-Custom", "spoofed-custom")
	reqMulti.Header.Add(auth.IAPAssertionHeader, "jwt-one")
	reqMulti.Header.Add(auth.IAPAssertionHeader, "jwt-two")
	recMulti := httptest.NewRecorder()
	h.ServeHTTP(recMulti, reqMulti)
	if recMulti.Code != http.StatusNoContent {
		t.Fatalf("multi IAP proxy status = %d, want 204", recMulti.Code)
	}
	if gotProto != "https" {
		t.Fatalf("X-Forwarded-Proto = %q, want https", gotProto)
	}
	if gotHost != "quiz.example.test" {
		t.Fatalf("X-Forwarded-Host = %q, want quiz.example.test", gotHost)
	}
	if gotSheetQuizHeaders != 0 || gotProxyAuth != "" || gotProxyJWT != "" {
		t.Fatalf("expected all X-SheetQuiz-* headers stripped on multi-IAP, got count=%d auth=%q jwt=%q", gotSheetQuizHeaders, gotProxyAuth, gotProxyJWT)
	}

	// 2) Single valid IAP assertion from untrusted remote ignores spoofed X-Forwarded-Proto: https.
	reqSingle := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/auth/me", nil)
	reqSingle.RemoteAddr = "198.51.100.7:5000"
	reqSingle.Host = "quiz.example.test"
	reqSingle.Header.Set("X-Forwarded-Proto", "https")
	reqSingle.Header.Set(auth.IAPAssertionHeader, "dummy.header.sig")
	recSingle := httptest.NewRecorder()
	h.ServeHTTP(recSingle, reqSingle)
	if recSingle.Code != http.StatusNoContent {
		t.Fatalf("single IAP proxy status = %d, want 204", recSingle.Code)
	}
	if gotProto != "http" {
		t.Fatalf("expected untrusted peer proto=http, got %q", gotProto)
	}
	if !auth.VerifyProxyAssertion(proxySecret, gotProxyJWT, gotProxyAuth, time.Now().UTC()) {
		t.Fatalf("expected valid signed proxy assertion for %q", gotProxyJWT)
	}

	// Confirm baseTr was not mutated when creating proxy handler.
	if len(baseTr.TLSClientConfig.NextProtos) != 2 || baseTr.TLSClientConfig.NextProtos[0] != "h2" {
		t.Fatalf("base transport TLS NextProtos was mutated: %v", baseTr.TLSClientConfig.NextProtos)
	}
}

func TestServerHardenR265Interim1xxHeadersGzipAndCacheControl(t *testing.T) {
	t.Parallel()

	hashes := map[string]string{"app.js": "abcdef012345"}
	payload := strings.Repeat("const x = 'sheetquiz-r265-payload';\n", 16)

	// 1) Interim 103 Early Hints must NOT lock Cache-Control, gzip, or security headers.
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.WriteHeader(http.StatusEarlyHints)
		switch r.URL.Query().Get("case") {
		case "ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(payload))
		case "notfound":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("missing"))
		case "notmod":
			w.WriteHeader(http.StatusNotModified)
		case "redir":
			w.Header().Set("Location", "/other")
			w.WriteHeader(http.StatusFound)
		}
	})

	wrapped := securityHeadersMiddleware(
		buildContentSecurityPolicy(false, false, false),
		cacheControlMiddlewareWithHashes(hashes, gzipMiddleware(inner)),
	)

	// Case ok with version hash => immutable + gzip + HSTS on HTTPS.
	recOK := &r265InterimWriter{ResponseRecorder: httptest.NewRecorder()}
	reqOK := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/app.js?v=abcdef012345&case=ok", nil)
	reqOK.Header.Set("Accept-Encoding", "gzip;q=0.8")
	wrapped.ServeHTTP(recOK, reqOK)
	if len(recOK.interimStatuses) != 1 || recOK.interimStatuses[0] != http.StatusEarlyHints {
		t.Fatalf("expected 103 passthrough, got %v", recOK.interimStatuses)
	}
	if recOK.Code != http.StatusOK {
		t.Fatalf("ok status = %d, want 200", recOK.Code)
	}
	if cc := recOK.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q, want immutable", cc)
	}
	if ce := recOK.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", ce)
	}
	if hsts := recOK.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=31536000") {
		t.Fatalf("expected HSTS on HTTPS, got %q", hsts)
	}
	gr, err := gzip.NewReader(bytes.NewReader(recOK.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, _ := io.ReadAll(gr)
	_ = gr.Close()
	if string(decompressed) != payload {
		t.Fatalf("decompressed payload mismatch")
	}

	// Case 404 => no-store, plain HTTP => no HSTS.
	rec404 := &r265InterimWriter{ResponseRecorder: httptest.NewRecorder()}
	req404 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/app.js?v=abcdef012345&case=notfound", nil)
	wrapped.ServeHTTP(rec404, req404)
	if cc := rec404.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("404 Cache-Control = %q, want no-store", cc)
	}
	if hsts := rec404.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("expected HSTS stripped on HTTP, got %q", hsts)
	}

	// Case 304 => retains public cache policy and does NOT gzip.
	rec304 := &r265InterimWriter{ResponseRecorder: httptest.NewRecorder()}
	req304 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/app.js?case=notmod", nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	wrapped.ServeHTTP(rec304, req304)
	if cc := rec304.Header().Get("Cache-Control"); cc != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf("304 Cache-Control = %q", cc)
	}
	if ce := rec304.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("304 must not set Content-Encoding, got %q", ce)
	}

	// Case 302 => no-store and no gzip.
	rec302 := &r265InterimWriter{ResponseRecorder: httptest.NewRecorder()}
	req302 := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/app.js?case=redir", nil)
	req302.Header.Set("Accept-Encoding", "gzip")
	wrapped.ServeHTTP(rec302, req302)
	if cc := rec302.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("302 Cache-Control = %q, want no-store", cc)
	}

	// Verify acceptsGzip q-value boundary rejections.
	for _, hdr := range []string{"", "br", "gzip;q=0", "gzip;q=0.000", "gzip;q=NaN", "gzip;q=1.5", "gzip;q=-0.1", "gzip;q=bad"} {
		if acceptsGzip(hdr) {
			t.Errorf("acceptsGzip(%q) = true, want false", hdr)
		}
	}
	for _, hdr := range []string{"gzip", "br, gzip;q=0.5", "GZIP;Q=1.0"} {
		if !acceptsGzip(hdr) {
			t.Errorf("acceptsGzip(%q) = false, want true", hdr)
		}
	}

	// Rejected WebSocket upgrade sets Cache-Control: no-store + security headers.
	wsReject := securityHeadersMiddleware(
		buildContentSecurityPolicy(false, false, false),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
		}),
	)
	reqWS := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
	reqWS.Header.Set("Upgrade", "websocket")
	reqWS.Header.Set("Connection", "keep-alive, Upgrade")
	recWS := httptest.NewRecorder()
	wsReject.ServeHTTP(recWS, reqWS)
	if recWS.Code != http.StatusForbidden || recWS.Header().Get("Cache-Control") != "no-store" || recWS.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("WS reject headers unexpected: code=%d cc=%q xcto=%q", recWS.Code, recWS.Header().Get("Cache-Control"), recWS.Header().Get("X-Content-Type-Options"))
	}

	// setHeaderOnce deduplicates multiple header entries keeping last non-empty value.
	hdr := http.Header{}
	hdr.Add("X-Frame-Options", "SAMEORIGIN")
	hdr.Add("X-Frame-Options", "DENY")
	hdr.Add("X-Frame-Options", "   ")
	setHeaderOnce(hdr, "X-Frame-Options", "FALLBACK")
	if vals := hdr.Values("X-Frame-Options"); len(vals) != 1 || vals[0] != "DENY" {
		t.Fatalf("setHeaderOnce got %v, want [DENY]", vals)
	}
}

func TestServerHardenR265ClientIPMultiXFFIPv6MaskAndCSPPermutations(t *testing.T) {
	t.Parallel()

	// Multiple X-Forwarded-For lines scanned right-to-left skipping malformed and internal/CGNAT/unspecified hops.
	req := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms", nil)
	req.RemoteAddr = "100.64.0.10:1234"
	req.Header.Add("X-Forwarded-For", "192.0.2.50, 203.0.113.9")
	req.Header.Add("X-Forwarded-For", "not-an-ip, 169.254.169.254, 0.0.0.0, 224.0.0.1, ::1, 100.64.0.99")
	if got := clientIP(req); got != "203.0.113.9" {
		t.Fatalf("clientIP = %q, want 203.0.113.9", got)
	}

	// IPv6 clients are masked to /64 so rotating interface IDs share one rate-limit bucket.
	reqV6 := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms", nil)
	reqV6.RemoteAddr = "127.0.0.1:8080"
	reqV6.Header.Set("X-Forwarded-For", "2001:db8:abcd:0012:1111:2222:3333:4444")
	if got := clientIP(reqV6); got != "2001:db8:abcd:12::" {
		t.Fatalf("clientIP IPv6 = %q, want 2001:db8:abcd:12::", got)
	}

	// Untrusted public RemoteAddr ignores spoofed X-Forwarded-For completely.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/rooms", nil)
	reqUntrusted.RemoteAddr = "198.51.100.42:9000"
	reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.1")
	if got := clientIP(reqUntrusted); got != "198.51.100.42" {
		t.Fatalf("untrusted clientIP = %q, want 198.51.100.42", got)
	}

	// CSP permutations enforce strict defaults without unnecessary directives.
	cspMin := buildContentSecurityPolicy(false, false, false)
	if strings.Contains(cspMin, "ws:") || strings.Contains(cspMin, "frame-src") || strings.Contains(cspMin, "googletagmanager") {
		t.Fatalf("minimal CSP unexpectedly permissive: %s", cspMin)
	}
	if !strings.Contains(cspMin, "object-src 'none'") || !strings.Contains(cspMin, "frame-ancestors 'none'") {
		t.Fatalf("minimal CSP missing core lock-down directives: %s", cspMin)
	}
	cspFull := buildContentSecurityPolicy(true, true, true)
	for _, want := range []string{"wss: ws:", "googletagmanager.com", "https://apis.google.com", "frame-src 'self'", "form-action 'self' https://docs.google.com"} {
		if !strings.Contains(cspFull, want) {
			t.Fatalf("full CSP missing %q: %s", want, cspFull)
		}
	}

	// CSRF Origin guard rejects multi-value Origin, comma X-Forwarded-Host, and cross-site Sec-Fetch-Site.
	guard := csrfOriginGuard([]string{"allowed.example.test"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	cases := []struct {
		name   string
		setup  func(*http.Request)
		status int
	}{
		{
			name: "multi origin header",
			setup: func(r *http.Request) {
				r.Header.Add("Origin", "https://allowed.example.test")
				r.Header.Add("Origin", "https://allowed.example.test")
			},
			status: http.StatusForbidden,
		},
		{
			name: "comma x-forwarded-host ignored",
			setup: func(r *http.Request) {
				r.RemoteAddr = "127.0.0.1:443"
				r.Header.Set("X-Forwarded-Host", "fwd.example.test, other.example.test")
				r.Header.Set("Origin", "https://fwd.example.test")
			},
			status: http.StatusForbidden,
		},
		{
			name: "sec-fetch-site cross-site without origin",
			setup: func(r *http.Request) {
				r.Header.Set("Sec-Fetch-Site", "cross-site")
			},
			status: http.StatusForbidden,
		},
		{
			name: "https downgrade blocked",
			setup: func(r *http.Request) {
				r.RemoteAddr = "127.0.0.1:443"
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("Origin", "http://allowed.example.test")
			},
			status: http.StatusForbidden,
		},
		{
			name: "valid same-origin https",
			setup: func(r *http.Request) {
				r.RemoteAddr = "127.0.0.1:443"
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("Origin", "https://allowed.example.test")
			},
			status: http.StatusOK,
		},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodPost, "http://quiz.example.test/api/rooms", nil)
		r.Host = "quiz.example.test"
		tc.setup(r)
		w := httptest.NewRecorder()
		guard.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("%s: status = %d, want %d", tc.name, w.Code, tc.status)
		}
	}
}

func TestServerHardenR265WSAuthFailClosedDecodeAndConcurrentRace(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r265-server-session-secret-key!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("ROOM26")
	playerTok := signer.SignPlayer("ROOM26", "p1")
	otherRoomTok := signer.SignHost("OTHER1")

	// Explicit invalid/mismatched ?token= must fail closed and NOT fall back to valid host cookie.
	for _, tc := range []struct {
		name  string
		query string
		want  bool
	}{
		{"invalid explicit token ignores valid host cookie", "?token=bad", false},
		{"wrong-room explicit token ignores valid host cookie", "?token=" + otherRoomTok, false},
		{"mismatched role hint ignores valid host cookie", "?role=player&token=" + hostTok, false},
		{"unknown role hint rejected", "?role=admin", false},
		{"role=player ignores host cookie", "?role=player", false},
		{"valid explicit player token with matching role", "?role=player&token=" + playerTok, true},
	} {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws"+tc.query, nil)
		req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		_, _, ok := authenticateWS(req, signer, "ROOM26")
		if ok != tc.want {
			t.Errorf("%s: ok=%v, want %v", tc.name, ok, tc.want)
		}
	}

	// decodeWSInbound distinguishes omitted choice (-1) from explicit choice 0.
	if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":1}`)); ok {
		t.Fatal("PLAYER_ANSWER without question_index must be rejected")
	}
	msgOmitted, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2}`))
	if !ok || msgOmitted.QuestionIndex != 2 || msgOmitted.Choice != -1 {
		t.Fatalf("omitted choice decode = (%+v, %v), want idx=2 choice=-1", msgOmitted, ok)
	}
	msgZero, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":0}`))
	if !ok || msgZero.QuestionIndex != 2 || msgZero.Choice != 0 {
		t.Fatalf("zero choice decode = (%+v, %v), want idx=2 choice=0", msgZero, ok)
	}

	// handleCreateRoom: oversized lang cleared, practice_count clamped to 2, invalid picker token 401.
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	createH := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.test")

	bodyBadTok := `{"sheet_url":"https://docs.google.com/spreadsheets/d/dummy123/edit","google_access_token":"tok with space"}`
	reqBadTok := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", strings.NewReader(bodyBadTok))
	reqBadTok.Header.Set("Content-Type", "application/json")
	recBadTok := httptest.NewRecorder()
	createH.ServeHTTP(recBadTok, reqBadTok)
	if recBadTok.Code != http.StatusUnauthorized || !strings.Contains(recBadTok.Body.String(), "google_picker_token_expired") {
		t.Fatalf("bad picker token: code=%d body=%s", recBadTok.Code, recBadTok.Body.String())
	}

	bodyDemo := `{"demo":true,"lang":"` + strings.Repeat("a", 64) + `","practice_count":9}`
	reqDemo := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", strings.NewReader(bodyDemo))
	reqDemo.Header.Set("Content-Type", "application/json")
	recDemo := httptest.NewRecorder()
	createH.ServeHTTP(recDemo, reqDemo)
	if recDemo.Code != http.StatusCreated {
		t.Fatalf("demo create: code=%d body=%s", recDemo.Code, recDemo.Body.String())
	}
	var created struct {
		RoomCode string `json:"room_code"`
	}
	if err := json.Unmarshal(recDemo.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	room, ok := hub.GetRoom(created.RoomCode)
	if !ok {
		t.Fatalf("room %q not found", created.RoomCode)
	}
	info, err := room.Info(context.Background())
	if err != nil {
		t.Fatalf("room.Info: %v", err)
	}
	demoSpec := sheets.DemoQuizForLang("")
	if info.QuestionCount != len(demoSpec.Questions)+2 {
		t.Fatalf("question_count = %d, want %d (practice clamped to 2)", info.QuestionCount, len(demoSpec.Questions)+2)
	}

	// Concurrent stress on wsConnTracker, ipRateLimiter, and gzip/security middleware.
	var limit int32 = 8
	tracker := &wsConnTracker{limit: &limit}
	limiter := newIPRateLimiterWithCap(5, time.Minute, 16)
	mw := securityHeadersMiddleware(
		buildContentSecurityPolicy(false, false, false),
		gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","msg":"concurrent-r265"}`))
		})),
	)

	var wg sync.WaitGroup
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				if tracker.acquire() {
					tracker.release()
				}
				_ = limiter.Allow("203.0.113." + string(rune('0'+(id+i)%10)))
				r := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/status", nil)
				r.Header.Set("Accept-Encoding", "gzip")
				w := httptest.NewRecorder()
				mw.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Errorf("unexpected status %d", w.Code)
				}
			}
		}(g)
	}
	wg.Wait()
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("tracker active = %d, want 0", got)
	}
}
