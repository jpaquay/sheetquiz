package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

func TestServerHardenR270SSRFRejectedAndPrivateSheetGuidance(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("dummy-r270-server-signing-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	handler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.test")

	ssrfURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://127.0.0.1:8080/internal",
		"http://[::1]:8080/internal",
		"http://metadata.google.internal/computeMetadata/v1/",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://docs.google.com.evil.example/spreadsheets/d/abc123/edit",
		"https://user:pass@docs.google.com/spreadsheets/d/abc123/edit",
	}
	for _, rawURL := range ssrfURLs {
		body, _ := json.Marshal(map[string]any{"sheet_url": rawURL})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("sheet_url %q: got status %d (%s), want 400 or 422", rawURL, rec.Code, rec.Body.String())
		}
	}

	// privateSheetAuthMessage matrix across all 4 (pickerEnabled, oauthConfigured) combinations.
	if got := privateSheetAuthMessage(false, false); got != "" {
		t.Fatalf("expected empty guidance when neither enabled, got %q", got)
	}
	for _, tc := range []struct {
		picker bool
		oauth  bool
		substr string
	}{
		{true, true, "Browse Google Drive"},
		{true, false, "one-file access"},
		{false, true, "Connect Google Sheets"},
	} {
		got := privateSheetAuthMessage(tc.picker, tc.oauth)
		if !strings.Contains(got, tc.substr) {
			t.Errorf("privateSheetAuthMessage(%v,%v) = %q, want substring %q", tc.picker, tc.oauth, got, tc.substr)
		}
	}

	// classifySheetLoadError mapping for wrapped sentinel and network errors.
	classifyCases := []struct {
		err        error
		wantStatus int
		wantSubstr string
	}{
		{fmt.Errorf("wrap: %w", sheets.ErrCSVTooLarge), http.StatusRequestEntityTooLarge, sheets.ErrCSVTooLarge.Error()},
		{fmt.Errorf("wrap: %w", sheets.ErrOAuthTokenExpired), http.StatusUnauthorized, sheets.ErrOAuthTokenExpired.Error()},
		{fmt.Errorf("wrap: %w", sheets.ErrSheetForbidden), http.StatusUnprocessableEntity, sheets.ErrSheetForbidden.Error()},
		{fmt.Errorf("wrap: %w", sheets.ErrPublicSheetAuthGate), http.StatusUnprocessableEntity, sheets.ErrPublicSheetAuthGate.Error()},
		{&url.Error{Op: "Get", URL: "https://example.test", Err: errors.New("dial failed")}, http.StatusBadGateway, "failed to fetch Google Sheet"},
		{&net.DNSError{Err: "no such host", Name: "example.test"}, http.StatusBadGateway, "failed to fetch Google Sheet"},
		{context.DeadlineExceeded, http.StatusBadGateway, "failed to fetch Google Sheet"},
		{context.Canceled, http.StatusBadGateway, "failed to fetch Google Sheet"},
		{errors.New("custom parse failure"), http.StatusUnprocessableEntity, "custom parse failure"},
	}
	for _, tc := range classifyCases {
		status, msg := classifySheetLoadError(tc.err)
		if status != tc.wantStatus || !strings.Contains(msg, tc.wantSubstr) {
			t.Errorf("classifySheetLoadError(%v) = (%d, %q), want (%d, contains %q)", tc.err, status, msg, tc.wantStatus, tc.wantSubstr)
		}
	}
}

func TestServerHardenR270ProxyHeadersOriginAndHTTPSDowngrade(t *testing.T) {
	t.Parallel()

	proxySecret := []byte("dummy-r270-proxy-hmac-secret-bytes")

	var (
		mu       sync.Mutex
		captured *http.Request
	)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		captured = r.Clone(context.Background())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()
	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.TLSClientConfig = upstream.Client().Transport.(*http.Transport).TLSClientConfig.Clone()

	proxy := newHostProxyHandlerWithTransport(upstreamURL, nil, proxySecret, tr)

	// 1. Spoofed X-SheetQuiz-* headers stripped; untrusted X-Forwarded-Proto ignored.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://host.example.test/host", nil)
	reqUntrusted.RemoteAddr = "198.51.100.25:51234"
	reqUntrusted.Host = "host.example.test"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	reqUntrusted.Header.Set("x-sheetquiz-proxy-auth", "spoofed")
	reqUntrusted.Header.Set("X-SheetQuiz-IAP-Assertion", "spoofed.jwt.value")
	reqUntrusted.Header.Set("X-SheetQuiz-Extra", "spoofed-extra")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, reqUntrusted)
	if rec.Code != http.StatusOK {
		t.Fatalf("untrusted proxy status = %d", rec.Code)
	}
	mu.Lock()
	got := captured
	mu.Unlock()
	if got.Host != upstreamURL.Host {
		t.Fatalf("upstream Host = %q, want %q", got.Host, upstreamURL.Host)
	}
	if got.Header.Get("X-Forwarded-Proto") != "http" {
		t.Fatalf("untrusted X-Forwarded-Proto = %q, want http", got.Header.Get("X-Forwarded-Proto"))
	}
	if got.Header.Get("X-Forwarded-Host") != "host.example.test" {
		t.Fatalf("X-Forwarded-Host = %q, want host.example.test", got.Header.Get("X-Forwarded-Host"))
	}
	for k := range got.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
			t.Fatalf("spoofed header %q leaked to upstream", k)
		}
	}

	// 2. Duplicate X-Goog-IAP-JWT-Assertion must NOT produce proxy attestation headers.
	reqDup := httptest.NewRequest(http.MethodGet, "http://host.example.test/host", nil)
	reqDup.RemoteAddr = "127.0.0.1:443"
	reqDup.Host = "host.example.test"
	reqDup.Header.Set("X-Forwarded-Proto", "https")
	reqDup.Header.Add(auth.IAPAssertionHeader, "hdr.pay.sig1")
	reqDup.Header.Add(auth.IAPAssertionHeader, "hdr.pay.sig2")
	rec = httptest.NewRecorder()
	proxy.ServeHTTP(rec, reqDup)
	if rec.Code != http.StatusOK {
		t.Fatalf("dup IAP proxy status = %d", rec.Code)
	}
	mu.Lock()
	got = captured
	mu.Unlock()
	if got.Header.Get(auth.ProxyAuthHeader) != "" || got.Header.Get(auth.ProxyIAPAssertionHeader) != "" {
		t.Fatal("duplicate IAP header must not emit proxy attestation headers")
	}
	if got.Header.Get("X-Forwarded-Proto") != "https" {
		t.Fatalf("trusted X-Forwarded-Proto = %q, want https", got.Header.Get("X-Forwarded-Proto"))
	}

	// 3. Single X-Goog-IAP-JWT-Assertion from trusted IPv6 loopback emits verifiable proxy HMAC.
	const fakeJWT = "eyJhbGciOiJFUzI1NiJ9.eyJzdWIiOiJ0ZXN0In0.sig"
	reqSingle := httptest.NewRequest(http.MethodGet, "http://host.example.test/host", nil)
	reqSingle.RemoteAddr = "[::1]:443"
	reqSingle.Host = "host.example.test"
	reqSingle.Header.Set("X-Forwarded-Proto", "https")
	reqSingle.Header.Set(auth.IAPAssertionHeader, fakeJWT)
	rec = httptest.NewRecorder()
	proxy.ServeHTTP(rec, reqSingle)
	if rec.Code != http.StatusOK {
		t.Fatalf("single IAP proxy status = %d", rec.Code)
	}
	mu.Lock()
	got = captured
	mu.Unlock()
	gotJWT := got.Header.Get(auth.ProxyIAPAssertionHeader)
	gotAuth := got.Header.Get(auth.ProxyAuthHeader)
	if gotJWT != fakeJWT || !auth.VerifyProxyAssertion(proxySecret, gotJWT, gotAuth, time.Now().UTC()) {
		t.Fatalf("invalid proxy attestation forwarded: jwt=%q auth=%q", gotJWT, gotAuth)
	}

	// CSRF / Origin guard & isTrustedOriginHost / parseOrigin edges.
	okHandler := csrfOriginGuard([]string{"allowed.example.test"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Duplicate Origin header -> 403.
	rDupOrigin := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", nil)
	rDupOrigin.Host = "quiz.example.test"
	rDupOrigin.Header.Add("Origin", "https://quiz.example.test")
	rDupOrigin.Header.Add("Origin", "https://evil.example.test")
	rec = httptest.NewRecorder()
	okHandler.ServeHTTP(rec, rDupOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin status = %d, want 403", rec.Code)
	}

	// Missing Origin with Sec-Fetch-Site: cross-site -> 403; same-origin -> 204.
	rCross := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", nil)
	rCross.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	okHandler.ServeHTTP(rec, rCross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site cross-site status = %d, want 403", rec.Code)
	}
	rSame := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", nil)
	rSame.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	okHandler.ServeHTTP(rec, rSame)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Sec-Fetch-Site same-origin status = %d, want 204", rec.Code)
	}

	// HTTPS downgrade rejected even for same host.
	rDowngrade := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", nil)
	rDowngrade.TLS = &tls.ConnectionState{}
	rDowngrade.Host = "quiz.example.test"
	rDowngrade.Header.Set("Origin", "http://quiz.example.test")
	if isTrustedOriginHost(rDowngrade, "http://quiz.example.test", []string{"quiz.example.test"}) {
		t.Fatal("HTTPS request must reject http Origin downgrade")
	}

	// Untrusted peer X-Forwarded-Host ignored; trusted single accepted; trusted comma-list rejected.
	rFwdUntrusted := httptest.NewRequest(http.MethodPost, "http://internal:8080/api/rooms", nil)
	rFwdUntrusted.RemoteAddr = "203.0.113.10:1234"
	rFwdUntrusted.Host = "internal:8080"
	rFwdUntrusted.Header.Set("X-Forwarded-Host", "fwd.example.test")
	if isTrustedOriginHost(rFwdUntrusted, "http://fwd.example.test", nil) {
		t.Fatal("untrusted peer X-Forwarded-Host must be ignored")
	}
	rFwdTrusted := httptest.NewRequest(http.MethodPost, "http://internal:8080/api/rooms", nil)
	rFwdTrusted.RemoteAddr = "127.0.0.1:443"
	rFwdTrusted.Host = "internal:8080"
	rFwdTrusted.Header.Set("X-Forwarded-Host", "FWD.EXAMPLE.TEST")
	if !isTrustedOriginHost(rFwdTrusted, "http://fwd.example.test", nil) {
		t.Fatal("trusted peer single X-Forwarded-Host should match")
	}
	rFwdTrusted.Header.Set("X-Forwarded-Host", "fwd.example.test, other.example.test")
	if isTrustedOriginHost(rFwdTrusted, "http://fwd.example.test", nil) {
		t.Fatal("comma-separated X-Forwarded-Host must be rejected")
	}

	for _, badOrigin := range []string{
		"ftp://quiz.example.test",
		"https://user@quiz.example.test",
		"https://quiz.example.test/path",
		"https://quiz.example.test?a=1",
		"https://quiz.example.test#frag",
		"https:",
	} {
		if _, _, ok := parseOrigin(badOrigin); ok {
			t.Errorf("parseOrigin(%q) should fail", badOrigin)
		}
	}
}

type r270InterimRecorder struct {
	*httptest.ResponseRecorder
	interim []int
}

func (r *r270InterimRecorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		r.interim = append(r.interim, status)
		return
	}
	r.ResponseRecorder.WriteHeader(status)
}

func TestServerHardenR270WSDecodeAuthAndCSPGzipEdges(t *testing.T) {
	t.Parallel()

	// decodeWSInbound: PLAYER_ANSWER requires question_index and distinguishes omitted/null choice from 0.
	if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":0}`)); ok {
		t.Fatal("PLAYER_ANSWER without question_index must fail")
	}
	msgOmitted, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":0}`))
	if !ok || msgOmitted.QuestionIndex != 0 || msgOmitted.Choice != -1 {
		t.Fatalf("omitted choice = (%+v, %v), want question_index=0 choice=-1", msgOmitted, ok)
	}
	msgNull, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":null}`))
	if !ok || msgNull.QuestionIndex != 2 || msgNull.Choice != -1 {
		t.Fatalf("null choice = (%+v, %v), want question_index=2 choice=-1", msgNull, ok)
	}
	msgZero, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`))
	if !ok || msgZero.QuestionIndex != 0 || msgZero.Choice != 0 {
		t.Fatalf("explicit choice 0 = (%+v, %v), want question_index=0 choice=0", msgZero, ok)
	}
	msgOther, ok := decodeWSInbound([]byte(`{"type":"HOST_NEXT","question_index":3,"choice":1}`))
	if !ok || msgOther.QuestionIndex != 3 || msgOther.Choice != 1 {
		t.Fatalf("non-answer msg = (%+v, %v)", msgOther, ok)
	}

	// authenticateWS: explicit invalid token fails closed even with valid cookies; whitespace falls back.
	signer, err := auth.NewSigner("dummy-r270-ws-auth-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("AB12CD")
	playerTok := signer.SignPlayer("AB12CD", "p-1")

	rBadTok := httptest.NewRequest(http.MethodGet, "/ws?room=AB12CD&token=invalid", nil)
	rBadTok.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if _, _, ok := authenticateWS(rBadTok, signer, "AB12CD"); ok {
		t.Fatal("invalid explicit token must fail closed even with valid host cookie")
	}

	rRoleMismatch := httptest.NewRequest(http.MethodGet, "/ws?room=AB12CD&role=host&token="+playerTok, nil)
	rRoleMismatch.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if _, _, ok := authenticateWS(rRoleMismatch, signer, "AB12CD"); ok {
		t.Fatal("player token with role=host must fail closed")
	}

	rUnknownRole := httptest.NewRequest(http.MethodGet, "/ws?room=AB12CD&role=admin&token="+hostTok, nil)
	if _, _, ok := authenticateWS(rUnknownRole, signer, "AB12CD"); ok {
		t.Fatal("unknown role hint must fail closed")
	}

	rSpaceTok := httptest.NewRequest(http.MethodGet, "/ws?room=AB12CD&token=%20%20", nil)
	rSpaceTok.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	role, pid, ok := authenticateWS(rSpaceTok, signer, "AB12CD")
	if !ok || role != auth.RolePlayer || pid != "p-1" {
		t.Fatalf("whitespace token fallback = (%q, %q, %v), want player p-1", role, pid, ok)
	}

	// acceptsGzip quality factor matrix.
	for _, tc := range []struct {
		hdr  string
		want bool
	}{
		{"", false},
		{"br, deflate", false},
		{"gzip;q=0", false},
		{"gzip;q=0.0", false},
		{"gzip;q=NaN", false},
		{"gzip;q=1.5", false},
		{"gzip;q=-0.1", false},
		{"gzip;q=abc", false},
		{"gzip;q=0.5", true},
		{"deflate, GZIP; q=1.0", true},
		{"gzip;q=0, gzip;q=0.2", true},
	} {
		if got := acceptsGzip(tc.hdr); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
		}
	}

	// gzipMiddleware skips excluded routes/methods and passes through interim 103 headers.
	plain := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/early" {
			w.Header().Add("Link", "</app.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("0123456789"))
	})
	gzHandler := gzipMiddleware(plain)

	for _, tc := range []struct {
		method string
		path   string
		hdrs   map[string]string
		wantGZ bool
	}{
		{http.MethodHead, "/data", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/data", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-3"}, false},
		{http.MethodGet, "/ws", map[string]string{"Accept-Encoding": "gzip", "Connection": "Upgrade", "Upgrade": "websocket"}, false},
		{http.MethodGet, "/healthz", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/api/healthz", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/readyz", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/icon.png", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/font.woff2", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/api/rooms/AB12CD/qr", map[string]string{"Accept-Encoding": "gzip"}, false},
		{http.MethodGet, "/early", map[string]string{"Accept-Encoding": "gzip"}, true},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		for k, v := range tc.hdrs {
			req.Header.Set(k, v)
		}
		rec := &r270InterimRecorder{ResponseRecorder: httptest.NewRecorder()}
		gzHandler.ServeHTTP(rec, req)
		if tc.path == "/early" && (len(rec.interim) != 1 || rec.interim[0] != http.StatusEarlyHints) {
			t.Errorf("%s: expected 103 passthrough, got %v", tc.path, rec.interim)
		}
		isGZ := rec.Header().Get("Content-Encoding") == "gzip"
		if isGZ != tc.wantGZ {
			t.Errorf("%s %s: gzip=%v, want %v", tc.method, tc.path, isGZ, tc.wantGZ)
		}
		if tc.wantGZ {
			if rec.Header().Get("Content-Length") != "" {
				t.Errorf("%s %s: compressed response must clear Content-Length", tc.method, tc.path)
			}
			if !strings.Contains(strings.ToLower(rec.Header().Get("Vary")), "accept-encoding") {
				t.Errorf("%s %s: missing Vary: Accept-Encoding", tc.method, tc.path)
			}
			zr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
			if err != nil {
				t.Fatalf("gzip.NewReader: %v", err)
			}
			out, err := io.ReadAll(zr)
			_ = zr.Close()
			if err != nil || string(out) != "0123456789" {
				t.Fatalf("gunzip = (%q, %v), want 0123456789", string(out), err)
			}
		}
	}
}

func TestServerHardenR270ConcurrentRoomExportJoinAndRateLimiterRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("dummy-r270-concurrent-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	joinH := handleJoinRoom(hub, signer)
	sessH := handleGetPlayerSession(hub, signer)
	exportH := handleExportRoomCSV(hub, signer)

	// Pre-seed formula-injection player names to verify CSV escaping under concurrent exports.
	formulaNames := []string{"=SUM(A1)", "\u200b=CMD", "\uff0b1", "Player-OK"}
	for _, name := range formulaNames {
		body, _ := json.Marshal(map[string]string{"name": name})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("code", room.Code)
		rec := httptest.NewRecorder()
		joinH.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("seed join %q status = %d: %s", name, rec.Code, rec.Body.String())
		}
	}

	limiter := newIPRateLimiterWithCap(4, time.Minute, 16)
	limit := int32(3)
	tracker := &wsConnTracker{limit: &limit}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				// Concurrent export verifying CSV formula sanitization.
				expReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
				expReq.SetPathValue("code", room.Code)
				expReq.Header.Set("Authorization", "Bearer "+hostTok)
				expRec := httptest.NewRecorder()
				exportH.ServeHTTP(expRec, expReq)
				if expRec.Code != http.StatusOK {
					t.Errorf("export status = %d", expRec.Code)
				} else {
					rows, err := csv.NewReader(bytes.NewReader(expRec.Body.Bytes())).ReadAll()
					if err != nil || len(rows) < 2 {
						t.Errorf("invalid csv rows: len=%d err=%v", len(rows), err)
					}
					for _, row := range rows[1:] {
						if len(row) >= 2 && (strings.HasPrefix(row[1], "=") || strings.HasPrefix(row[1], "\uff0b") || strings.HasPrefix(row[1], "\u200b=")) {
							t.Errorf("unsanitized CSV cell: %q", row[1])
						}
					}
				}

				// Concurrent join + session lookup.
				name := fmt.Sprintf("P%d-%d", id, i)
				jb, _ := json.Marshal(map[string]string{"name": name})
				jReq := httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", bytes.NewReader(jb))
				jReq.Header.Set("Content-Type", "application/json")
				jReq.SetPathValue("code", room.Code)
				jRec := httptest.NewRecorder()
				joinH.ServeHTTP(jRec, jReq)

				sReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
				sReq.SetPathValue("code", room.Code)
				sRec := httptest.NewRecorder()
				sessH.ServeHTTP(sRec, sReq)

				// Bounded IP limiter under eviction pressure.
				_ = limiter.Allow(fmt.Sprintf("198.51.100.%d", (id*20+i)%40))

				// WS connection tracker acquire/release invariant.
				if tracker.acquire() {
					if cur := tracker.active.Load(); cur > limit || cur < 0 {
						t.Errorf("wsConnTracker active out of bounds: %d", cur)
					}
					tracker.release()
				}
			}
		}(g)
	}
	wg.Wait()

	limiter.mu.Lock()
	buckets := len(limiter.buckets)
	limiter.mu.Unlock()
	if buckets > 16 {
		t.Fatalf("ipRateLimiter exceeded maxBuckets: %d > 16", buckets)
	}
	if cur := tracker.active.Load(); cur != 0 {
		t.Fatalf("wsConnTracker leaked active connections: %d", cur)
	}
}
