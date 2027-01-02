package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"math"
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

type r258InterimRecorder struct {
	hdr      http.Header
	statuses []int
	body     bytes.Buffer
}

func (r *r258InterimRecorder) Header() http.Header { return r.hdr }
func (r *r258InterimRecorder) WriteHeader(code int) {
	r.statuses = append(r.statuses, code)
}
func (r *r258InterimRecorder) Write(p []byte) (int, error) { return r.body.Write(p) }

func TestServerHardenR258HostProxySkipsUnsignedIAPHeader(t *testing.T) {
	proxySecret := []byte("r258-proxy-shared-secret-32bytes")

	var gotIAP, gotAuth string
	var hasIAP, hasAuth bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hasIAP = len(r.Header.Values(auth.ProxyIAPAssertionHeader)) > 0
		hasAuth = len(r.Header.Values(auth.ProxyAuthHeader)) > 0
		gotIAP = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotAuth = r.Header.Get(auth.ProxyAuthHeader)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	upURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}

	// Optional IAP mode (iap == nil) forwards valid JWT signed, but must drop malformed/oversized JWTs
	// where auth.SignProxyAssertion returns "".
	handler := newHostProxyHandlerWithTransport(upURL, nil, proxySecret, nil)
	badCases := []struct {
		name string
		jwt  string
	}{
		{"internal_space", "hdr.pay load.sig"},
		{"cf_rune", "hdr.pay\u200b.sig"},
		{"oversized", strings.Repeat("a", 8193)},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			hasIAP, hasAuth = false, false
			gotIAP, gotAuth = "", ""
			req := httptest.NewRequest(http.MethodGet, "https://host.example.test/api/rooms", nil)
			req.Header.Set(auth.IAPAssertionHeader, tc.jwt)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if hasIAP || hasAuth || gotIAP != "" || gotAuth != "" {
				t.Fatalf("expected proxy IAP/auth headers omitted for bad JWT, got hasIAP=%v(%q) hasAuth=%v(%q)", hasIAP, gotIAP, hasAuth, gotAuth)
			}
		})
	}

	t.Run("valid_jwt_signed", func(t *testing.T) {
		hasIAP, hasAuth = false, false
		gotIAP, gotAuth = "", ""
		validJWT := "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln"
		req := httptest.NewRequest(http.MethodGet, "https://host.example.test/api/rooms", nil)
		req.Header.Set(auth.IAPAssertionHeader, "  "+validJWT+"  ")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if !hasIAP || !hasAuth || gotIAP != validJWT {
			t.Fatalf("expected signed headers for valid JWT, got hasIAP=%v(%q) hasAuth=%v(%q)", hasIAP, gotIAP, hasAuth, gotAuth)
		}
		if !auth.VerifyProxyAssertion(proxySecret, validJWT, gotAuth, time.Now().UTC()) {
			t.Fatalf("VerifyProxyAssertion rejected proxy signature %q", gotAuth)
		}
	})
}

func TestServerHardenR258GzipInterim1xxAndCacheControlEdges(t *testing.T) {
	t.Run("acceptsGzip_quality_edges", func(t *testing.T) {
		cases := []struct {
			hdr  string
			want bool
		}{
			{"gzip;q=0.000", false},
			{"gzip;q=1.5", false},
			{"gzip;q=0.8;q=0", false},
			{"gzip;q=abc", false},
			{"gzip;q=NaN", false},
			{"gzip;level=5;q=0.7", true},
			{"br;q=1.0, gzip;q=0.001", true},
			{"deflate, GZIP", true},
		}
		for _, tc := range cases {
			if got := acceptsGzip(tc.hdr); got != tc.want {
				t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
			}
		}
	})

	t.Run("gzip_interim_103_and_non_compressible_statuses", func(t *testing.T) {
		body := strings.Repeat("sheetquiz-r258-payload-", 10)
		h := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/hints":
				w.Header().Add("Link", "</app.js>; rel=preload")
				w.WriteHeader(http.StatusEarlyHints)
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, body)
			case "/empty-text":
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusOK)
			case "/no-content":
				w.WriteHeader(http.StatusNoContent)
			case "/not-modified":
				w.WriteHeader(http.StatusNotModified)
			}
		}))

		req := httptest.NewRequest(http.MethodGet, "/hints", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := &r258InterimRecorder{hdr: make(http.Header)}
		h.ServeHTTP(rec, req)
		if len(rec.statuses) != 2 || rec.statuses[0] != http.StatusEarlyHints || rec.statuses[1] != http.StatusOK {
			t.Fatalf("/hints statuses = %v, want [103 200]", rec.statuses)
		}
		if rec.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("/hints Content-Encoding = %q, want gzip", rec.Header().Get("Content-Encoding"))
		}
		gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
		if err != nil {
			t.Fatalf("gzip.NewReader(/hints): %v", err)
		}
		defer gr.Close()
		got, err := io.ReadAll(gr)
		if err != nil || string(got) != body {
			t.Fatalf("decoded /hints = (%q, %v), want %q", string(got), err, body)
		}

		// Empty 200 OK text/plain still closes gzip stream cleanly.
		reqEmpty := httptest.NewRequest(http.MethodGet, "/empty-text", nil)
		reqEmpty.Header.Set("Accept-Encoding", "gzip")
		recEmpty := httptest.NewRecorder()
		h.ServeHTTP(recEmpty, reqEmpty)
		if recEmpty.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("/empty-text Content-Encoding = %q, want gzip", recEmpty.Header().Get("Content-Encoding"))
		}
		grEmpty, err := gzip.NewReader(bytes.NewReader(recEmpty.Body.Bytes()))
		if err != nil {
			t.Fatalf("gzip.NewReader(/empty-text): %v", err)
		}
		emptyGot, err := io.ReadAll(grEmpty)
		_ = grEmpty.Close()
		if err != nil || len(emptyGot) != 0 {
			t.Fatalf("decoded /empty-text = (%q, %v), want empty", string(emptyGot), err)
		}

		for _, p := range []string{"/no-content", "/not-modified"} {
			r := httptest.NewRequest(http.MethodGet, p, nil)
			r.Header.Set("Accept-Encoding", "gzip")
			rw := httptest.NewRecorder()
			h.ServeHTTP(rw, r)
			if ce := rw.Header().Get("Content-Encoding"); ce != "" {
				t.Errorf("%s Content-Encoding = %q, want empty", p, ce)
			}
		}
	})

	t.Run("cacheControl_cleaned_paths_and_extended_connect_ws", func(t *testing.T) {
		hashes := map[string]string{"app.js": "deadbeef1234"}
		h := cacheControlMiddlewareWithHashes(hashes, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))

		noStorePaths := []string{"/api//rooms", "/host//index.html", "/static/../api/rooms", "/ws"}
		for _, p := range noStorePaths {
			req := httptest.NewRequest(http.MethodGet, p, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("GET %s Cache-Control = %q, want no-store", p, cc)
			}
		}

		// RFC 8441 Extended CONNECT websocket request bypasses cache-control middleware.
		wsReq := httptest.NewRequest(http.MethodConnect, "/ws/voice", nil)
		wsReq.Proto = "websocket"
		wsRec := httptest.NewRecorder()
		h.ServeHTTP(wsRec, wsReq)
		if cc := wsRec.Header().Get("Cache-Control"); cc != "" {
			t.Errorf("CONNECT websocket Cache-Control = %q, want empty", cc)
		}

		// Versioned asset gets immutable only when ?v= matches.
		reqMatch := httptest.NewRequest(http.MethodGet, "/app.js?v=deadbeef1234", nil)
		recMatch := httptest.NewRecorder()
		h.ServeHTTP(recMatch, reqMatch)
		if cc := recMatch.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("matching hash Cache-Control = %q", cc)
		}
		reqMismatch := httptest.NewRequest(http.MethodGet, "/app.js?v=wrong", nil)
		recMismatch := httptest.NewRecorder()
		h.ServeHTTP(recMismatch, reqMismatch)
		if cc := recMismatch.Header().Get("Cache-Control"); cc != "public, max-age=300, stale-while-revalidate=600" {
			t.Errorf("mismatch hash Cache-Control = %q", cc)
		}
	})

	t.Run("wsSecurityHeadersWriter_preserves_101_and_secures_403", func(t *testing.T) {
		csp := "default-src 'self'"
		h := securityHeadersMiddleware(csp, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("reject") == "1" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, "denied")
				return
			}
			w.WriteHeader(http.StatusSwitchingProtocols)
		}))

		r101 := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r101.Header.Set("Upgrade", "websocket")
		r101.Header.Set("Connection", "keep-alive, Upgrade")
		w101 := httptest.NewRecorder()
		h.ServeHTTP(w101, r101)
		if w101.Code != http.StatusSwitchingProtocols {
			t.Fatalf("101 status = %d", w101.Code)
		}
		if w101.Header().Get("Cache-Control") != "" {
			t.Fatalf("101 should not inject Cache-Control, got %q", w101.Header().Get("Cache-Control"))
		}

		r403 := httptest.NewRequest(http.MethodGet, "/ws?reject=1", nil)
		r403.Header.Set("Upgrade", "websocket")
		r403.Header.Set("Connection", "Upgrade")
		w403 := httptest.NewRecorder()
		h.ServeHTTP(w403, r403)
		if w403.Code != http.StatusForbidden {
			t.Fatalf("403 status = %d", w403.Code)
		}
		if w403.Header().Get("Cache-Control") != "no-store" || w403.Header().Get("Content-Security-Policy") != csp {
			t.Fatalf("rejected WS missing security headers: cc=%q csp=%q",
				w403.Header().Get("Cache-Control"), w403.Header().Get("Content-Security-Policy"))
		}
	})
}

func TestServerHardenR258ClientIPMultipartAndHostAuthPrecedence(t *testing.T) {
	t.Run("clientIP_multi_xff_and_ipv6_masking", func(t *testing.T) {
		r1 := httptest.NewRequest(http.MethodGet, "/", nil)
		r1.RemoteAddr = "100.64.0.10:443"
		r1.Header.Add("X-Forwarded-For", "203.0.113.10, garbage")
		r1.Header.Add("X-Forwarded-For", "10.0.0.1, 0.0.0.0, 224.0.0.1")
		if got := clientIP(r1); got != "203.0.113.10" {
			t.Errorf("clientIP multi-XFF = %q, want 203.0.113.10", got)
		}

		r2 := httptest.NewRequest(http.MethodGet, "/", nil)
		r2.RemoteAddr = "127.0.0.1:8080"
		r2.Header.Set("X-Forwarded-For", "::ffff:198.51.100.7")
		if got := clientIP(r2); got != "198.51.100.7" {
			t.Errorf("clientIP v4-mapped = %q, want 198.51.100.7", got)
		}

		r3 := httptest.NewRequest(http.MethodGet, "/", nil)
		r3.RemoteAddr = "127.0.0.1:8080"
		r3.Header.Set("X-Forwarded-For", "2001:db8:abcd:1234:1111:2222:3333:4444")
		if got := clientIP(r3); got != "2001:db8:abcd:1234::" {
			t.Errorf("clientIP v6 /64 = %q, want 2001:db8:abcd:1234::", got)
		}

		r4 := httptest.NewRequest(http.MethodGet, "/", nil)
		r4.RemoteAddr = "192.0.2.9:5555"
		r4.Header.Set("X-Forwarded-For", "203.0.113.99")
		if got := clientIP(r4); got != "192.0.2.9" {
			t.Errorf("clientIP untrusted proxy = %q, want 192.0.2.9", got)
		}
	})

	t.Run("parseCreateRoomMultipart_edges", func(t *testing.T) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("questions", "empty.csv")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(nil)
		_ = mw.WriteField("questions_csv", "question,type,correct_answer\nQ?,text,A")
		_ = mw.WriteField("wait_for_read", "not-a-bool")
		_ = mw.WriteField("practice_count", "not-an-int")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		parsed, status, err := parseCreateRoomMultipart(rec, req)
		if err != nil || status != 0 {
			t.Fatalf("parseCreateRoomMultipart = (status=%d, err=%v), want ok", status, err)
		}
		if parsed.QuestionsCSV != "" {
			t.Errorf("expected empty first file part to take precedence, got %q", parsed.QuestionsCSV)
		}
		if parsed.WaitForRead != nil || parsed.PracticeCount != 0 {
			t.Errorf("expected invalid optional flags ignored, got wfr=%v pc=%d", parsed.WaitForRead, parsed.PracticeCount)
		}

		// Non-integer default_time_sec returns 422.
		var bad bytes.Buffer
		mw2 := multipart.NewWriter(&bad)
		_ = mw2.WriteField("default_time_sec", "abc")
		_ = mw2.Close()
		req2 := httptest.NewRequest(http.MethodPost, "/api/rooms", &bad)
		req2.Header.Set("Content-Type", mw2.FormDataContentType())
		_, status2, err2 := parseCreateRoomMultipart(httptest.NewRecorder(), req2)
		if err2 == nil || status2 != http.StatusUnprocessableEntity {
			t.Fatalf("bad default_time_sec = (status=%d, err=%v), want 422", status2, err2)
		}
	})

	t.Run("authenticateHostRequest_precedence_and_export_filename", func(t *testing.T) {
		signer, err := auth.NewSigner("r258-server-signer-secret-32byte")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hostTok := signer.SignHost("R258")
		playerTok := signer.SignPlayer("R258", "p-1")

		// Bearer player token + valid host cookie succeeds as host.
		reqBoth := httptest.NewRequest(http.MethodGet, "/api/rooms/R258/export.csv", nil)
		reqBoth.Header.Set("Authorization", "Bearer "+playerTok)
		reqBoth.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if status, ok := authenticateHostRequest(reqBoth, signer, "R258"); !ok || status != http.StatusOK {
			t.Fatalf("player bearer + host cookie = (%d, %v), want (200, true)", status, ok)
		}

		// Player token only -> 403.
		reqPlayer := httptest.NewRequest(http.MethodGet, "/api/rooms/R258/export.csv", nil)
		reqPlayer.Header.Set("Authorization", "Bearer "+playerTok)
		if status, ok := authenticateHostRequest(reqPlayer, signer, "R258"); ok || status != http.StatusForbidden {
			t.Fatalf("player only = (%d, %v), want (403, false)", status, ok)
		}

		// Invalid token -> 401.
		reqBad := httptest.NewRequest(http.MethodGet, "/api/rooms/R258/export.csv", nil)
		reqBad.Header.Set("Authorization", "Bearer invalid")
		if status, ok := authenticateHostRequest(reqBad, signer, "R258"); ok || status != http.StatusUnauthorized {
			t.Fatalf("invalid token = (%d, %v), want (401, false)", status, ok)
		}

		if got := sanitizeFilenameCode("ab/..\\r258!"); got != "258" {
			t.Errorf("sanitizeFilenameCode lowercase/symbols = %q, want 258", got)
		}
		if got := sanitizeFilenameCode("!!!"); got != "ROOM" {
			t.Errorf("sanitizeFilenameCode empty = %q, want ROOM", got)
		}
		if got := sanitizeFilenameCode(strings.Repeat("Z", 40)); len(got) != 32 {
			t.Errorf("sanitizeFilenameCode cap len = %d, want 32", len(got))
		}
	})
}

func TestServerHardenR258ConcurrentRateLimiterWSDecodeAndProxyRace(t *testing.T) {
	t.Run("decodeWSInbound_and_wsMsgRateLimiter_edges", func(t *testing.T) {
		if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":0}`)); ok {
			t.Fatal("PLAYER_ANSWER without question_index must fail")
		}
		msgNilChoice, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":null}`))
		if !ok || msgNilChoice.QuestionIndex != 2 || msgNilChoice.Choice != -1 {
			t.Fatalf("PLAYER_ANSWER null choice = (%+v, %v), want q=2 choice=-1", msgNilChoice, ok)
		}
		msgZero, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":3,"choice":0}`))
		if !ok || msgZero.QuestionIndex != 3 || msgZero.Choice != 0 {
			t.Fatalf("PLAYER_ANSWER choice 0 = (%+v, %v), want q=3 choice=0", msgZero, ok)
		}
		if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":"3","choice":0}`)); ok {
			t.Fatal("string question_index must fail")
		}
		if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":3,"choice":1.5}`)); ok {
			t.Fatal("float choice must fail")
		}

		// wsMsgRateLimiter handles nil nowFn and backward clock jump without refilling.
		var clk atomic.Int64
		base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		clk.Store(base.UnixNano())
		rl := newWSMsgRateLimiter(false)
		rl.nowFn = nil
		if !rl.allow() {
			t.Fatal("expected allow() with nil nowFn to succeed")
		}
		rl.nowFn = func() time.Time { return time.Unix(0, clk.Load()) }
		rl.tokens = 0
		rl.lastSeen = base
		clk.Store(base.Add(-10 * time.Second).UnixNano())
		if rl.allow() {
			t.Fatal("backward clock must not refill wsMsgRateLimiter tokens")
		}
		if rl.lastSeen != base {
			t.Fatalf("backward clock must not move lastSeen backward: got %v want %v", rl.lastSeen, base)
		}
		if math.IsNaN(rl.tokens) {
			t.Fatal("tokens became NaN")
		}
	})

	t.Run("ipRateLimiter_and_proxy_race", func(t *testing.T) {
		var clk atomic.Int64
		base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
		clk.Store(base.UnixNano())
		lim := newIPRateLimiterWithCap(4, time.Second, 8)
		lim.nowFn = func() time.Time { return time.Unix(0, clk.Load()) }

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()
		upURL, err := url.Parse(upstream.URL)
		if err != nil {
			t.Fatalf("parse upstream: %v", err)
		}
		proxy := newHostProxyHandlerWithTransport(upURL, nil, []byte("r258-race-proxy-secret-32-bytes!"), nil)

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 25; j++ {
					if j%5 == 0 {
						clk.Store(base.Add(time.Duration(j-10) * 50 * time.Millisecond).UnixNano())
					}
					ip := "203.0.113." + string(rune('1'+(i+j)%9))
					_ = lim.Allow(ip)

					req := httptest.NewRequest(http.MethodGet, "https://host.example.test/api/healthz", nil)
					if (i+j)%2 == 0 {
						req.Header.Set(auth.IAPAssertionHeader, "eyJhbGciOiJFUzI1NiJ9.e30.sig")
					} else {
						req.Header.Set(auth.IAPAssertionHeader, "bad jwt with space")
					}
					rec := httptest.NewRecorder()
					proxy.ServeHTTP(rec, req)
				}
			}()
		}
		wg.Wait()
	})
}
