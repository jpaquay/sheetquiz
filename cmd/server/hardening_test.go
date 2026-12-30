package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"mime/multipart"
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

func TestSecurityHeadersBypassAndDeduplicationHardening(t *testing.T) {
	signer, err := auth.NewSigner("sec-header-hardening-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/healthz", handleHealth)
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	// 1. Spoofed Upgrade: websocket headers on non-WS paths must NOT bypass security headers or Cache-Control.
	hostToken := signer.SignHost(room.Code)
	for _, tc := range []struct {
		name     string
		path     string
		auth     string
		wantCC   string
		wantCode int
	}{
		{"root html", "/", "", "no-store", http.StatusOK},
		{"api healthz", "/api/healthz", "", "no-store", http.StatusOK},
		{"static css", "/styles.css", "", "public, max-age=300, stale-while-revalidate=600", http.StatusOK},
		{"export csv", "/api/rooms/" + room.Code + "/export.csv", hostToken, "no-store", http.StatusOK},
	} {
		t.Run("spoofed_upgrade_"+tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+tc.path, nil)
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Connection", "keep-alive, Upgrade")
			req.Header.Set("X-Forwarded-Proto", "https")
			if tc.auth != "" {
				req.Header.Set("Authorization", "Bearer "+tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", tc.path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantCode {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantCode)
			}
			for _, hdr := range []string{
				"Content-Security-Policy",
				"X-Content-Type-Options",
				"X-Frame-Options",
				"Referrer-Policy",
				"Cross-Origin-Opener-Policy",
				"Cross-Origin-Resource-Policy",
				"Permissions-Policy",
				"Strict-Transport-Security",
			} {
				if vals := resp.Header.Values(hdr); len(vals) != 1 || strings.TrimSpace(vals[0]) == "" {
					t.Fatalf("header %s = %v, want single non-empty value", hdr, vals)
				}
			}
			if got := resp.Header.Get("Cache-Control"); got != tc.wantCC {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.wantCC)
			}
		})
	}

	// 2. Non-upgrade GET /ws still receives security headers on HTTP error response.
	wsErrReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/ws?room=NOPE00", nil)
	wsErrReq.Header.Set("X-Forwarded-Proto", "https")
	wsErrResp, err := http.DefaultClient.Do(wsErrReq)
	if err != nil {
		t.Fatalf("plain GET /ws: %v", err)
	}
	_ = wsErrResp.Body.Close()
	if wsErrResp.StatusCode != http.StatusNotFound {
		t.Fatalf("plain GET /ws status = %d, want 404", wsErrResp.StatusCode)
	}
	if wsErrResp.Header.Get("X-Content-Type-Options") != "nosniff" || wsErrResp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("plain GET /ws missing security headers: %v", wsErrResp.Header)
	}

	// 3. Direct isWebSocketRequest unit checks.
	if isWebSocketRequest(nil) {
		t.Fatal("nil request should not be treated as WS")
	}
	spoof := httptest.NewRequest(http.MethodGet, "/", nil)
	spoof.Header.Set("Upgrade", "websocket")
	spoof.Header.Set("Connection", "upgrade")
	if isWebSocketRequest(spoof) {
		t.Fatal("non-WS path should not be treated as WS")
	}
	postWS := httptest.NewRequest(http.MethodPost, "/ws", nil)
	postWS.Header.Set("Upgrade", "websocket")
	postWS.Header.Set("Connection", "upgrade")
	if isWebSocketRequest(postWS) {
		t.Fatal("POST /ws should not be treated as WS")
	}
	missingConn := httptest.NewRequest(http.MethodGet, "/ws", nil)
	missingConn.Header.Set("Upgrade", "websocket")
	if isWebSocketRequest(missingConn) {
		t.Fatal("GET /ws without Connection: upgrade should not be treated as WS")
	}
	validWS := httptest.NewRequest(http.MethodGet, "/ws/voice", nil)
	validWS.Header.Set("Upgrade", "WebSocket")
	validWS.Header.Set("Connection", "keep-alive, Upgrade")
	if !isWebSocketRequest(validWS) {
		t.Fatal("valid HTTP/1.1 /ws/voice upgrade should be treated as WS")
	}
	h2WS := httptest.NewRequest(http.MethodConnect, "/ws", nil)
	h2WS.Proto = "websocket"
	if !isWebSocketRequest(h2WS) {
		t.Fatal("valid HTTP/2 CONNECT /ws should be treated as WS")
	}

	// 4. setHeaderOnce ignores trailing blank values, deduplicates, and deletes empty stray headers.
	h := http.Header{}
	h.Add("Content-Security-Policy", "default-src 'none'")
	h.Add("Content-Security-Policy", "   ")
	setHeaderOnce(h, "Content-Security-Policy", "default-src 'self'")
	if vals := h.Values("Content-Security-Policy"); len(vals) != 1 || vals[0] != "default-src 'none'" {
		t.Fatalf("setHeaderOnce trailing blank = %v, want [default-src 'none']", vals)
	}
	h2 := http.Header{}
	h2.Add("Content-Security-Policy", "")
	h2.Add("Content-Security-Policy", "  ")
	setHeaderOnce(h2, "Content-Security-Policy", "default-src 'self'")
	if vals := h2.Values("Content-Security-Policy"); len(vals) != 1 || vals[0] != "default-src 'self'" {
		t.Fatalf("setHeaderOnce all blank = %v, want [default-src 'self']", vals)
	}
	h3 := http.Header{}
	h3.Add("Strict-Transport-Security", "   ")
	setHeaderOnce(h3, "Strict-Transport-Security", "")
	if vals := h3.Values("Strict-Transport-Security"); len(vals) != 0 {
		t.Fatalf("setHeaderOnce blank with empty fallback = %v, want deleted", vals)
	}

	// 5. Concurrent requests under -race.
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/healthz", nil)
			if idx%2 == 0 {
				req.Header.Set("X-Forwarded-Proto", "https")
				req.Header.Set("Upgrade", "websocket")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("concurrent GET: %v", err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.Header.Get("Content-Security-Policy") == "" {
				t.Errorf("missing CSP on concurrent request %d", idx)
			}
		}(i)
	}
	wg.Wait()
}

func TestContentSecurityPolicyMatrix(t *testing.T) {
	for _, analytics := range []bool{false, true} {
		for _, picker := range []bool{false, true} {
			for _, insecureWS := range []bool{false, true} {
				csp := buildContentSecurityPolicy(analytics, picker, insecureWS)
				if strings.Contains(csp, "'unsafe-eval'") {
					t.Fatalf("CSP must not contain unsafe-eval: %q", csp)
				}
				for _, required := range []string{
					"default-src 'self'",
					"object-src 'none'",
					"base-uri 'self'",
					"frame-ancestors 'none'",
					"upgrade-insecure-requests",
					"form-action 'self'",
				} {
					if !strings.Contains(csp, required) {
						t.Fatalf("CSP missing %q: %q", required, csp)
					}
				}
				if got := strings.Contains(csp, " ws:"); got != insecureWS {
					t.Fatalf("CSP ws: present=%v, want %v (csp=%q)", got, insecureWS, csp)
				}
				if got := strings.Contains(csp, "https://www.googletagmanager.com"); got != analytics {
					t.Fatalf("CSP analytics present=%v, want %v (csp=%q)", got, analytics, csp)
				}
				if got := strings.Contains(csp, "frame-src "); got != picker {
					t.Fatalf("CSP frame-src present=%v, want %v (csp=%q)", got, picker, csp)
				}
				if got := strings.Contains(csp, "https://apis.google.com"); got != picker {
					t.Fatalf("CSP picker present=%v, want %v (csp=%q)", got, picker, csp)
				}
				// Ensure script-src and style-src-elem do not allow 'unsafe-inline'.
				for _, dir := range strings.Split(csp, ";") {
					trimmed := strings.TrimSpace(dir)
					if strings.HasPrefix(trimmed, "script-src ") || strings.HasPrefix(trimmed, "style-src-elem ") {
						if strings.Contains(trimmed, "'unsafe-inline'") {
							t.Fatalf("directive must not allow unsafe-inline: %q", trimmed)
						}
					}
				}
			}
		}
	}
}

func TestCSVExportAndSanitizerHardening(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"zwsp vertical tab", "\u200b\vhello", "'\u200b\vhello"},
		{"bom form feed formula", "\ufeff\f=1+1", "'\ufeff\f=1+1"},
		{"nbsp tab trigger", "\u00a0\t@evil", "'\u00a0\t@evil"},
		{"zwsp nul formula", "\u200b\x00=1", "'\u200b\x00=1"},
		{"fullwidth equals", "\uff1d1+1", "'\uff1d1+1"},
		{"fullwidth plus", "\uff0b1+1", "'\uff0b1+1"},
		{"fullwidth minus", "\uff0d1+1", "'\uff0d1+1"},
		{"fullwidth at", "\uff20cmd", "'\uff20cmd"},
		{"pipe dde", "|'calc'!A0", "'|'calc'!A0"},
		{"benign spaces", "  Alice", "  Alice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeCSVCell(tc.in); got != tc.want {
				t.Fatalf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	longCode := strings.Repeat("A", 64)
	if got := sanitizeFilenameCode(longCode); len(got) != 32 {
		t.Fatalf("sanitizeFilenameCode length = %d, want 32", len(got))
	}

	// Empty room (0 players) CSV export returns header-only CSV with strict headers.
	srv, signer, _, room := setupTestServer(t)
	hostToken := signer.SignHost(room.Code)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/rooms/"+room.Code+"/export.csv", nil)
	req.Header.Set("Authorization", "Bearer "+hostToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET empty export.csv: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatalf("parse empty export csv: %v", err)
	}
	if len(rows) != 1 || strings.Join(rows[0], ",") != "rank,name,score,streak,connected" {
		t.Fatalf("unexpected empty export rows: %v", rows)
	}
}

func TestCSVExportTiesUnicodeAndFormulaHomoglyphs(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want string
	}{
		{"fullwidth pipe", "\uff5c'calc'!A0", "'\uff5c'calc'!A0"},
		{"unicode minus", "\u2212SUM(A1:A2)", "'\u2212SUM(A1:A2)"},
		{"small plus", "\ufe621+1", "'\ufe621+1"},
		{"small minus", "\ufe631+1", "'\ufe631+1"},
		{"small equals", "\ufe661+1", "'\ufe661+1"},
		{"zwsp fullwidth pipe", "\u200b\uff5ccmd", "'\u200b\uff5ccmd"},
		{"nbsp unicode minus", "\u00a0\u221210", "'\u00a0\u221210"},
		{"bom small equals", "\ufeff\ufe66cmd", "'\ufeff\ufe66cmd"},
		{"unicode ls formula", "\u2028=1+1", "'\u2028=1+1"},
		{"unicode ps formula", "\u2029+2", "'\u2029+2"},
		{"benign cjk", "田中太郎", "田中太郎"},
		{"benign accented", "Zoë", "Zoë"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeCSVCell(tc.in); got != tc.want {
				t.Fatalf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Deterministic tie ordering (all score 0) with formula-like and Unicode names under concurrent exports.
	srv, signer, _, room := setupTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, name := range []string{"Zoë", "=SUM(A1:A2)", "Alpha", "\uff5ccmd", "Alpha"} {
		if _, err := room.JoinPlayer(ctx, name); err != nil {
			t.Fatalf("JoinPlayer(%q): %v", name, err)
		}
	}
	hostToken := signer.SignHost(room.Code)
	exportURL := srv.URL + "/api/rooms/" + room.Code + "/export.csv"

	var wg sync.WaitGroup
	var baselines [8][][]string
	for i := range baselines {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, exportURL, nil)
			req.Header.Set("Authorization", "Bearer "+hostToken)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("GET export.csv[%d]: %v", idx, err)
				return
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("export[%d] status = %d, want 200", idx, resp.StatusCode)
				return
			}
			rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
			if err != nil {
				t.Errorf("csv parse[%d]: %v", idx, err)
				return
			}
			baselines[idx] = rows
		}(i)
	}
	wg.Wait()

	wantOrder := []string{"'=SUM(A1:A2)", "Alpha", "Alpha #2", "Zoë", "'\uff5ccmd"}
	for idx, rows := range baselines {
		if len(rows) != len(wantOrder)+1 {
			t.Fatalf("export[%d] row count = %d, want %d (%v)", idx, len(rows), len(wantOrder)+1, rows)
		}
		for i, wantName := range wantOrder {
			if rows[i+1][0] != string(rune('1'+i)) || rows[i+1][1] != wantName || rows[i+1][2] != "0" {
				t.Fatalf("export[%d] row %d = %v, want rank=%d name=%q score=0", idx, i+1, rows[i+1], i+1, wantName)
			}
		}
	}
}

func TestHTTPMethodAndContentTypeValidation(t *testing.T) {
	signer, err := auth.NewSigner("http-validation-hardening-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	googleOAuth, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{CookieKey: signer.KeyMaterial()})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, googleOAuth, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	// 1. Disallowed HTTP methods return 405 Method Not Allowed.
	methodCases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/rooms"},
		{http.MethodPut, "/api/rooms"},
		{http.MethodGet, "/api/rooms/" + room.Code + "/join"},
		{http.MethodPost, "/api/rooms/" + room.Code + "/export.csv"},
		{http.MethodDelete, "/api/rooms/" + room.Code},
		{http.MethodPost, "/api/rooms/" + room.Code + "/session"},
		{http.MethodGet, "/api/oauth/google/disconnect"},
		{http.MethodPost, "/healthz"},
	}
	for _, tc := range methodCases {
		t.Run("method_"+tc.method+"_"+tc.path, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, srv.URL+tc.path, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tc.method, tc.path, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s status = %d, want 405", tc.method, tc.path, resp.StatusCode)
			}
			if tc.method == http.MethodGet && resp.Header.Get("Allow") != http.MethodPost {
				t.Fatalf("%s %s Allow = %q, want POST", tc.method, tc.path, resp.Header.Get("Allow"))
			}
		})
	}

	// 2. Unsupported or malformed Content-Type headers return 415 on POST /api/rooms.
	for _, badCT := range []string{
		"text/plain",
		"application/x-www-form-urlencoded",
		"application/xml",
		"application/jsonevil",
		"multipart/form-dataevil",
		"application/json; =bad",
	} {
		t.Run("create_bad_ct_"+badCT, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", strings.NewReader(`{"demo":true}`))
			req.Header.Set("Content-Type", badCT)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST /api/rooms (%s): %v", badCT, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Fatalf("POST /api/rooms Content-Type=%q status=%d, want 415", badCT, resp.StatusCode)
			}
		})
	}

	// 3. Valid Content-Type headers with charset/case and multipart work on POST /api/rooms.
	for _, goodCT := range []string{
		"application/json; charset=utf-8",
		"APPLICATION/JSON",
	} {
		t.Run("create_good_ct_"+goodCT, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", strings.NewReader(`{"demo":true}`))
			req.Header.Set("Content-Type", goodCT)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST /api/rooms (%s): %v", goodCT, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("POST /api/rooms Content-Type=%q status=%d, want 201", goodCT, resp.StatusCode)
			}
		})
	}

	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("questions", "question,option_a,option_b,correct_option\nQ?,A,B,A\n")
	_ = mw.Close()
	mpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", &mpBuf)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpResp, err := http.DefaultClient.Do(mpReq)
	if err != nil {
		t.Fatalf("POST multipart /api/rooms: %v", err)
	}
	_, _ = io.Copy(io.Discard, mpResp.Body)
	_ = mpResp.Body.Close()
	if mpResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST multipart /api/rooms status=%d, want 201", mpResp.StatusCode)
	}

	// 4. Unsupported/malformed Content-Type returns 415 on POST /api/rooms/{code}/join; JSON with charset succeeds.
	for _, badCT := range []string{
		"text/plain",
		"application/x-www-form-urlencoded",
		"multipart/form-data; boundary=abc",
		"application/jsonevil",
		"application/json; =bad",
	} {
		t.Run("join_bad_ct_"+badCT, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Alice"}`))
			req.Header.Set("Content-Type", badCT)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("POST join (%s): %v", badCT, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Fatalf("POST join Content-Type=%q status=%d, want 415", badCT, resp.StatusCode)
			}
		})
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var req *http.Request
			want := http.StatusUnsupportedMediaType
			if idx%2 == 0 {
				req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Player"}`))
				req.Header.Set("Content-Type", "application/json; charset=utf-8")
				want = http.StatusCreated
			} else {
				req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Player"}`))
				req.Header.Set("Content-Type", "text/plain")
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Errorf("concurrent join[%d]: %v", idx, err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("concurrent join[%d] status=%d, want %d", idx, resp.StatusCode, want)
			}
		}(i)
	}
	wg.Wait()
}

func TestCreateRoomBoundsRateLimiterAndProxyHeaderRace(t *testing.T) {
	// 1. newIPRateLimiterWithCap guards non-positive burst and window against NaN/Inf.
	lim := newIPRateLimiterWithCap(0, 0, 0)
	if !lim.Allow("198.51.100.1") {
		t.Fatal("expected first request allowed with normalized burst=1 window=1m")
	}
	if lim.Allow("198.51.100.1") {
		t.Fatal("expected second immediate request throttled with burst=1")
	}

	// 2. Host proxy strips non-canonical x-sheetquiz- headers inserted directly into r.Header.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(strings.ToLower(k), "x-sheetquiz-") {
				t.Errorf("upstream leaked spoofed header %q", k)
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	targetURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	proxy := newHostProxyHandler(targetURL, nil, nil)
	preq := httptest.NewRequest(http.MethodGet, "http://proxy.local/", nil)
	preq.Header["x-sheetquiz-spoofed"] = []string{"evil"}
	prec := httptest.NewRecorder()
	proxy.ServeHTTP(prec, preq)
	if prec.Code != http.StatusOK {
		t.Fatalf("proxy status = %d, want 200", prec.Code)
	}

	// 3. Concurrent handleCreateRoom bounds checks (oversized sheet_url, unsafe token, invalid body)
	// and valid demo creation with oversized lang reset cleanly under -race.
	signer, err := auth.NewSigner("create-room-bounds-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	h := handleCreateRoom(hub, signer, iap, nil, pickerConfig{}, "https://quiz.example.com")

	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			var payload map[string]any
			wantStatus := http.StatusBadRequest
			switch idx % 4 {
			case 0:
				payload = map[string]any{"sheet_url": "https://docs.google.com/spreadsheets/d/" + strings.Repeat("x", maxSheetURLLen)}
			case 1:
				payload = map[string]any{"sheet_url": "https://docs.google.com/spreadsheets/d/abc", "google_access_token": "tok\r\nX-Injected: 1"}
				wantStatus = http.StatusUnauthorized
			case 2:
				payload = map[string]any{"sheet_url": "https://docs.google.com/spreadsheets/d/abc", "google_access_token": strings.Repeat("t", maxGoogleAccessTokenLen+1)}
				wantStatus = http.StatusUnauthorized
			default:
				payload = map[string]any{"demo": true, "lang": strings.Repeat("e", maxLangLen+1)}
				wantStatus = http.StatusCreated
			}
			body, _ := json.Marshal(payload)
			req := httptest.NewRequest(http.MethodPost, "https://quiz.example.com/api/rooms", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != wantStatus {
				t.Errorf("case %d status = %d, want %d (body=%s)", idx, rec.Code, wantStatus, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()
}
