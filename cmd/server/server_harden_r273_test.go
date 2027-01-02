package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR273MultipartSynthesizeMetaAndPickerGuards(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	signer, err := auth.NewSigner("r273-server-signer-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	handler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.test")

	t.Run("synthesizeMetaCSV escapes RFC4180 delimiters and omits empty metadata", func(t *testing.T) {
		empty, err := synthesizeMetaCSV("  ", "\t", 0)
		if err != nil || empty != "" {
			t.Fatalf("expected empty meta CSV, got %q err=%v", empty, err)
		}
		raw, err := synthesizeMetaCSV("Quiz, \"Round 1\"\nLine2", "speed", 25)
		if err != nil {
			t.Fatalf("synthesizeMetaCSV: %v", err)
		}
		recs, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatalf("parse synthesized CSV: %v", err)
		}
		if len(recs) != 2 || recs[1][0] != "Quiz, \"Round 1\"\nLine2" || recs[1][1] != "25" || recs[1][2] != "speed" {
			t.Fatalf("unexpected synthesized CSV records: %#v", recs)
		}
	})

	t.Run("multipart valid upload with file alias practice clamp and wait_for_read", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", "questions.csv")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = io.WriteString(fw, "question,option_a,option_b,correct_option\n2+2?,3,4,B\n")
		_ = mw.WriteField("title", "Quiz, \"R273\"")
		_ = mw.WriteField("scoring_mode", "standard")
		_ = mw.WriteField("default_time_sec", "20")
		_ = mw.WriteField("wait_for_read", "true")
		_ = mw.WriteField("practice_count", "99")
		_ = mw.WriteField("lang", strings.Repeat("x", maxLangLen+10))
		if err := mw.Close(); err != nil {
			t.Fatalf("mw.Close: %v", err)
		}

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if out["title"] != "Quiz, \"R273\"" || out["scoring_mode"] != "standard" {
			t.Fatalf("unexpected room metadata: %#v", out)
		}
		code, _ := out["room_code"].(string)
		room, ok := hub.GetRoom(code)
		if !ok {
			t.Fatalf("created room %q not found", code)
		}
		defer room.Stop()
		info, err := room.Info(context.Background())
		if err != nil {
			t.Fatalf("room.Info: %v", err)
		}
		// Practice count > 2 must clamp to 2 (1 real + 2 practice = 3).
		if info.QuestionCount != 3 {
			t.Fatalf("expected clamped question count 3, got %d", info.QuestionCount)
		}
	})

	t.Run("multipart invalid default_time_sec returns 422", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("questions_csv", "question,option_a,option_b,correct_option\n1+1?,2,3,A\n")
		_ = mw.WriteField("default_time_sec", "not-a-number")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("multipart oversized form value returns 413", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("questions_csv", strings.Repeat("a", sheets.MaxCSVBytes+32))
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("multipart invalid wait_for_read and practice_count ignored cleanly", func(t *testing.T) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		_ = mw.WriteField("demo", "true")
		_ = mw.WriteField("wait_for_read", "maybe")
		_ = mw.WriteField("practice_count", "abc")
		_ = mw.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/rooms", &body)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("expected 201, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("picker token with unsafe header char or oversize fails 401 without echoing token", func(t *testing.T) {
		for _, tok := range []string{
			"dummy-tok\r\nX-Injected: yes",
			"dummy-tok\tspace",
			strings.Repeat("t", maxGoogleAccessTokenLen+1),
		} {
			payload, _ := json.Marshal(map[string]any{
				"sheet_url":           "https://docs.google.com/spreadsheets/d/12345678901234567890/edit",
				"google_access_token": tok,
			})
			req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401, got %d body=%s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "google_picker_token_expired") {
				t.Fatalf("unexpected error body: %s", rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "dummy-tok") {
				t.Fatalf("response echoed unsafe token: %s", rec.Body.String())
			}
		}
	})

	t.Run("oversize sheet_url returns 400", func(t *testing.T) {
		payload, _ := json.Marshal(map[string]any{
			"sheet_url": "https://docs.google.com/spreadsheets/d/" + strings.Repeat("a", maxSheetURLLen),
		})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d body=%s", rec.Code, rec.Body.String())
		}
	})
}

func TestServerHardenR273ExportClosedRoomHostAuthPrecedenceAndSanitizers(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	signer, err := auth.NewSigner("r273-export-signer-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, "player-1")
	otherHostTok := signer.SignHost("OTHER1")

	exportHandler := handleExportRoomCSV(hub, signer)

	t.Run("invalid bearer falls back to valid host cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
		req.SetPathValue("code", room.Code)
		req.Header.Set("Authorization", "Bearer invalid-token")
		req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		rec := httptest.NewRecorder()
		exportHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
			t.Fatalf("expected text/csv, got %q", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("expected no-store, got %q", cc)
		}
	})

	t.Run("invalid bearer with valid player cookie returns 403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
		req.SetPathValue("code", room.Code)
		req.Header.Set("Authorization", "Bearer bad-token")
		req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		rec := httptest.NewRecorder()
		exportHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("wrong room host cookie returns 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
		req.SetPathValue("code", room.Code)
		req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: otherHostTok})
		rec := httptest.NewRecorder()
		exportHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("closed room still in hub returns 410 Gone", func(t *testing.T) {
		room.Stop()
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
		req.SetPathValue("code", room.Code)
		req.Header.Set("Authorization", "Bearer "+hostTok)
		rec := httptest.NewRecorder()
		exportHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusGone {
			t.Fatalf("expected 410, got %d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("sanitizeCSVCell covers unicode confusables and leading controls", func(t *testing.T) {
		dangerous := []string{
			"=SUM(A1)",
			"+1+1",
			"-2",
			"@cmd",
			"|ls",
			"\t=cmd",
			"\r+cmd",
			"\n-cmd",
			"\vfoo",
			"\ffoo",
			"  \u200b\uff1dSUM(1)",
			"\ufeff\u221210",
			"\uff0b1",
			"\uff0d1",
			"\uff20x",
			"\uff5cy",
			"\ufe62a",
			"\ufe63b",
			"\ufe66c",
		}
		for _, in := range dangerous {
			got := sanitizeCSVCell(in)
			if !strings.HasPrefix(got, "'") {
				t.Fatalf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", in, got)
			}
		}
		if got := sanitizeCSVCell("Plain Value 42"); got != "Plain Value 42" {
			t.Fatalf("unexpected escape on safe value: %q", got)
		}
		if got := sanitizeCSVCell(""); got != "" {
			t.Fatalf("expected empty string, got %q", got)
		}
	})

	t.Run("sanitizeFilenameCode strips unsafe chars truncates and falls back", func(t *testing.T) {
		if got := sanitizeFilenameCode("ab-!@#"); got != "ROOM" {
			t.Fatalf("expected ROOM fallback, got %q", got)
		}
		if got := sanitizeFilenameCode(strings.Repeat("A9", 30)); len(got) != 32 {
			t.Fatalf("expected length 32, got %d (%q)", len(got), got)
		}
		if got := sanitizeFilenameCode("R1-B2"); got != "R1B2" {
			t.Fatalf("expected R1B2, got %q", got)
		}
	})
}

func TestServerHardenR273WSConnTrackerClosedRoomAndNonTextFrames(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	signer, err := auth.NewSigner("r273-ws-signer-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	defer room.Stop()

	wsCap := int32(1)
	tracker := &wsConnTracker{limit: &wsCap}
	wsHandler := handleWS(hub, signer, nil, tracker)
	srv := httptest.NewServer(wsHandler)
	defer srv.Close()

	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, "p1")
	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http")

	t.Run("explicit invalid token does not fall back to valid cookie", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&token=bogus", nil)
		req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
		if _, _, ok := authenticateWS(req, signer, room.Code); ok {
			t.Fatal("expected explicit invalid token to fail closed despite valid host cookie")
		}
	})

	t.Run("role hint mismatch and unknown role fail closed", func(t *testing.T) {
		req1 := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&role=host&token="+url.QueryEscape(playerTok), nil)
		if _, _, ok := authenticateWS(req1, signer, room.Code); ok {
			t.Fatal("expected player token with role=host to fail")
		}
		req2 := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&role=admin&token="+url.QueryEscape(hostTok), nil)
		if _, _, ok := authenticateWS(req2, signer, room.Code); ok {
			t.Fatal("expected unknown role hint to fail")
		}
	})

	t.Run("tracker capacity returns 503 and binary or invalid JSON frames are ignored", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		conn, _, err := websocket.Dial(ctx, wsBase+"/?room="+room.Code+"&token="+url.QueryEscape(hostTok), nil)
		if err != nil {
			t.Fatalf("host websocket.Dial: %v", err)
		}
		defer conn.Close(websocket.StatusNormalClosure, "")

		// Second connection must be rejected with 503 while tracker capacity (1) is full.
		resp, err := http.Get(srv.URL + "/?room=" + room.Code + "&token=" + url.QueryEscape(playerTok))
		if err != nil {
			t.Fatalf("second GET: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 when tracker full, got %d", resp.StatusCode)
		}

		// Drain initial snapshot frame.
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatalf("read initial snapshot: %v", err)
		}
		// Start a background reader so coder/websocket can process the server pong frame.
		readCtx, stopRead := context.WithCancel(ctx)
		readDone := make(chan struct{})
		go func() {
			defer close(readDone)
			for {
				if _, _, err := conn.Read(readCtx); err != nil {
					return
				}
			}
		}()
		// Binary frame and malformed JSON must be ignored without closing the connection.
		if err := conn.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02, 0x03}); err != nil {
			t.Fatalf("write binary frame: %v", err)
		}
		if err := conn.Write(ctx, websocket.MessageText, []byte("{not-json")); err != nil {
			t.Fatalf("write invalid json frame: %v", err)
		}
		// Send valid ping to prove loop is still alive and responsive.
		if err := conn.Ping(ctx); err != nil {
			t.Fatalf("ping after ignored frames: %v", err)
		}
		stopRead()
		<-readDone
	})

	t.Run("closed room rejects WS registration with StatusGoingAway", func(t *testing.T) {
		// Wait for the prior subtest's closed WS connection to release its tracker slot (cap=1).
		deadline := time.Now().Add(2 * time.Second)
		for tracker.active.Load() != 0 {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for wsConnTracker slot release (active=%d)", tracker.active.Load())
			}
			time.Sleep(5 * time.Millisecond)
		}

		closedRoom, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		tok := signer.SignHost(closedRoom.Code)
		closedRoom.Stop()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		conn, _, err := websocket.Dial(ctx, wsBase+"/?room="+closedRoom.Code+"&token="+url.QueryEscape(tok), nil)
		if err != nil {
			t.Fatalf("websocket.Dial closed room: %v", err)
		}
		defer conn.CloseNow()
		_, _, readErr := conn.Read(ctx)
		if readErr == nil {
			t.Fatal("expected read error on closed room")
		}
		if status := websocket.CloseStatus(readErr); status != websocket.StatusGoingAway {
			t.Fatalf("expected StatusGoingAway, got %v (err=%v)", status, readErr)
		}
	})
}

func TestServerHardenR273ProxyTransportCloneDuplicateIAPAssetsAndEviction(t *testing.T) {
	t.Parallel()

	t.Run("proxy strips spoofed X-SheetQuiz headers skips duplicate IAP headers and clones TLS config", func(t *testing.T) {
		var gotHeaders http.Header
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotHeaders = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		defer upstream.Close()

		target, _ := url.Parse(upstream.URL)
		baseTr := &http.Transport{
			TLSClientConfig: &tls.Config{
				MinVersion: tls.VersionTLS12,
				NextProtos: []string{"h2", "http/1.1"},
			},
		}
		proxySecret := []byte("r273-proxy-secret-0123456789abcdef")
		proxy := newHostProxyHandlerWithTransport(target, nil, proxySecret, baseTr)

		// Caller's TLSClientConfig must not be mutated.
		if len(baseTr.TLSClientConfig.NextProtos) != 2 || baseTr.TLSClientConfig.NextProtos[0] != "h2" {
			t.Fatalf("base transport TLSClientConfig mutated: %#v", baseTr.TLSClientConfig.NextProtos)
		}

		// Duplicate IAP assertion headers must not produce proxy assertion headers.
		req := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
		req.Header.Add(auth.IAPAssertionHeader, "jwt-one")
		req.Header.Add(auth.IAPAssertionHeader, "jwt-two")
		req.Header.Set("x-sheetquiz-spoof", "evil")
		req.Header.Set(auth.ProxyAuthHeader, "spoof-sig")
		rec := httptest.NewRecorder()
		proxy.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if gotHeaders.Get("X-Sheetquiz-Spoof") != "" {
			t.Fatal("expected spoofed x-sheetquiz-* header stripped")
		}
		if gotHeaders.Get(auth.ProxyAuthHeader) != "" || gotHeaders.Get(auth.ProxyIAPAssertionHeader) != "" {
			t.Fatal("expected duplicate IAP headers not to be signed/forwarded")
		}

		// Nil base transport path must also work cleanly.
		nilBaseProxy := newHostProxyHandlerWithTransport(target, nil, proxySecret, nil)
		req2 := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
		req2.Header.Set(auth.IAPAssertionHeader, "single-jwt")
		rec2 := httptest.NewRecorder()
		nilBaseProxy.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec2.Code)
		}
		if gotHeaders.Get(auth.ProxyAuthHeader) == "" || gotHeaders.Get(auth.ProxyIAPAssertionHeader) != "single-jwt" {
			t.Fatalf("expected signed proxy assertion headers, got auth=%q jwt=%q",
				gotHeaders.Get(auth.ProxyAuthHeader), gotHeaders.Get(auth.ProxyIAPAssertionHeader))
		}
	})

	t.Run("rewriteAssetURLs and renderIndexHTML preserve unhashed assets and reject bad GA IDs", func(t *testing.T) {
		in := `<script src="./core.js"></script><link rel="stylesheet" href="./missing.css">`
		out := rewriteAssetURLs(in, map[string]string{"core.js": "abc123", "missing.css": ""})
		if !strings.Contains(out, `./core.js?v=abc123`) {
			t.Fatalf("expected hashed core.js, got %s", out)
		}
		if !strings.Contains(out, `./missing.css"`) {
			t.Fatalf("expected unhashed missing.css unchanged, got %s", out)
		}

		noGA := string(renderIndexHTML(`bad"><script>`, "bad domain"))
		if strings.Contains(noGA, "sq-ga-id") || strings.Contains(noGA, "analyticsPlaceholder") {
			t.Fatalf("expected invalid GA ID to be stripped cleanly")
		}
		withGA := string(renderIndexHTML("G-TEST12345", "bad domain;x"))
		if !strings.Contains(withGA, `content="G-TEST12345"`) {
			t.Fatalf("expected valid GA ID meta tag")
		}
		if strings.Contains(withGA, "sq-ga-domain") {
			t.Fatalf("expected invalid GA cookie domain omitted")
		}
	})

	t.Run("ipRateLimiter evictLocked enforces maxBuckets on all-fresh entries", func(t *testing.T) {
		now := time.Unix(1_700_000_000, 0)
		lim := newIPRateLimiterWithCap(1, 10*time.Minute, 3)
		lim.nowFn = func() time.Time { return now }

		// Use RFC 5737 TEST-NET addresses (no LAN IPs).
		for i := 1; i <= 6; i++ {
			ip := fmt.Sprintf("192.0.2.%d", i)
			_ = lim.Allow(ip)
			now = now.Add(time.Second)
		}
		lim.mu.Lock()
		n := len(lim.buckets)
		lim.mu.Unlock()
		if n > 3 {
			t.Fatalf("expected buckets capped at 3, got %d", n)
		}
	})
}

func TestServerHardenR273ConcurrentProxyExportAndLimiterRace(t *testing.T) {
	t.Parallel()

	hub := game.NewHub(5*time.Minute, time.Minute)
	signer, err := auth.NewSigner("r273-race-signer-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	defer room.Stop()
	hostTok := signer.SignHost(room.Code)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	proxy := newHostProxyHandlerWithTransport(target, nil, []byte("r273-race-proxy-secret-0123456789"), nil)
	exportHandler := handleExportRoomCSV(hub, signer)
	lim := newIPRateLimiterWithCap(10, time.Minute, 8)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export", nil)
				req.SetPathValue("code", room.Code)
				req.Header.Set("Authorization", "Bearer "+hostTok)
				rec := httptest.NewRecorder()
				exportHandler.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("export status=%d", rec.Code)
				}

				preq := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
				preq.Header.Set(auth.IAPAssertionHeader, "race-jwt")
				prec := httptest.NewRecorder()
				proxy.ServeHTTP(prec, preq)
				if prec.Code != http.StatusOK {
					t.Errorf("proxy status=%d", prec.Code)
				}

				_ = lim.Allow(fmt.Sprintf("198.51.100.%d", (id*10+i)%20))
			}
		}(g)
	}
	wg.Wait()
}
