package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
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

type r269HijackRecorder struct {
	*httptest.ResponseRecorder
	hijacked bool
}

func (r *r269HijackRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	r.hijacked = true
	return nil, nil, nil
}

func TestServerHardenR269ConfigValidatorsCSPAndOriginHelpers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"g-abc12345", "G-ABC12345"},
		{"G-12345", ""},           // too short (5)
		{"G-123456789012345", ""}, // too long (15)
		{"UA-123456-1", ""},
	} {
		if got := validGAMeasurementID(tc.in); got != tc.want {
			t.Errorf("validGAMeasurementID(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, tc := range []struct {
		in   string
		want string
	}{
		{".Example.TEST", "example.test"},
		{"localhost", ""},
		{"a..example.test", ""},
		{"-bad.example.test", ""},
		{"bad-.example.test", ""},
		{"example.test/path", ""},
	} {
		if got := validGACookieDomain(tc.in); got != tc.want {
			t.Errorf("validGACookieDomain(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if !isLocalHTTPMode("", "http://localhost:8080") {
		t.Fatal("expected local HTTP mode for empty/http URLs")
	}
	if isLocalHTTPMode("http://localhost:8080", "HTTPS://host.example.test") {
		t.Fatal("expected non-local mode when either URL uses https://")
	}

	origins := allowedOriginPatterns(
		"https://app.example.test/x",
		"https://APP.example.test",
		"*, https://extra.example.test, *.wildcard.test, plain.example.test",
	)
	joined := strings.Join(origins, ",")
	if joined != "app.example.test,extra.example.test,plain.example.test" {
		t.Fatalf("unexpected allowedOriginPatterns: %q", joined)
	}

	rewritten := rewriteAssetURLs(
		`<script src="./app.js"></script><link href="./style.css?v=1"><script src="./missing.js"></script>`,
		map[string]string{"app.js": "abc123", "style.css": "def456"},
	)
	if !strings.Contains(rewritten, `./app.js?v=abc123`) ||
		!strings.Contains(rewritten, `./style.css?v=1`) ||
		!strings.Contains(rewritten, `./missing.js`) {
		t.Fatalf("unexpected rewriteAssetURLs output: %q", rewritten)
	}

	cspFull := buildContentSecurityPolicy(true, true, true)
	for _, want := range []string{"googletagmanager.com", "apis.google.com", "frame-src", " ws:"} {
		if !strings.Contains(cspFull, want) {
			t.Fatalf("CSP missing %q: %s", want, cspFull)
		}
	}
	cspMin := buildContentSecurityPolicy(false, false, false)
	for _, forbid := range []string{"googletagmanager.com", "apis.google.com", "frame-src", " ws:"} {
		if strings.Contains(cspMin, forbid) {
			t.Fatalf("minimal CSP unexpectedly contains %q: %s", forbid, cspMin)
		}
	}
}

func TestServerHardenR269StaticAssetStoreETagRangeHeadAndTraversal(t *testing.T) {
	t.Parallel()

	var nilStore *staticAssetStore
	nilRec := httptest.NewRecorder()
	nilStore.handleIndex().ServeHTTP(nilRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if nilRec.Code != http.StatusNotFound {
		t.Fatalf("nil store handleIndex expected 404, got %d", nilRec.Code)
	}

	body := []byte(strings.Repeat("sheetquiz-r269-static-payload-", 20))
	entry := newStaticAssetEntry("app.js", body)
	if len(entry.gz) == 0 {
		t.Fatal("expected gzipped bytes for compressible entry >= 128 bytes")
	}
	store := &staticAssetStore{
		index: newStaticAssetEntry("index.html", []byte("<!doctype html><html>ok</html>")),
		files: map[string]*staticAssetEntry{"app.js": entry},
	}

	// Weak ETag across multiple If-None-Match header lines takes precedence over Range.
	req304 := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req304.Header.Add("If-None-Match", `"other"`)
	req304.Header.Add("If-None-Match", "W/"+entry.etag)
	req304.Header.Set("Range", "bytes=0-9")
	rec304 := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for matching weak ETag, got %d", rec304.Code)
	}

	// Range request serves 206 uncompressed even when client accepts gzip.
	reqRange := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqRange.Header.Set("Accept-Encoding", "gzip")
	reqRange.Header.Set("Range", "bytes=0-8")
	recRange := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent || recRange.Header().Get("Content-Encoding") != "" || recRange.Body.String() != "sheetquiz" {
		t.Fatalf("unexpected Range response: code=%d enc=%q body=%q", recRange.Code, recRange.Header().Get("Content-Encoding"), recRange.Body.String())
	}

	// HEAD with gzip returns headers and empty body.
	reqHead := httptest.NewRequest(http.MethodHead, "/app.js", nil)
	reqHead.Header.Set("Accept-Encoding", "gzip")
	recHead := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusOK || recHead.Header().Get("Content-Encoding") != "gzip" || recHead.Body.Len() != 0 {
		t.Fatalf("unexpected HEAD gzip response: code=%d enc=%q len=%d", recHead.Code, recHead.Header().Get("Content-Encoding"), recHead.Body.Len())
	}

	// Traversal resolves cleanly to index entry.
	reqTrav := httptest.NewRequest(http.MethodGet, "/a/../index.html", nil)
	recTrav := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(recTrav, reqTrav)
	if recTrav.Code != http.StatusOK || !strings.Contains(recTrav.Body.String(), "<html>ok</html>") {
		t.Fatalf("unexpected traversal response: code=%d body=%q", recTrav.Code, recTrav.Body.String())
	}

	// Wildcard If-None-Match returns 304; GET gzip decompresses identically.
	reqWild := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqWild.Header.Set("If-None-Match", "*")
	recWild := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(recWild, reqWild)
	if recWild.Code != http.StatusNotModified {
		t.Fatalf("expected 304 for wildcard If-None-Match, got %d", recWild.Code)
	}
	reqGz := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	store.handleFS(nil).ServeHTTP(recGz, reqGz)
	gr, err := gzip.NewReader(bytes.NewReader(recGz.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	plain, _ := io.ReadAll(gr)
	_ = gr.Close()
	if !bytes.Equal(plain, body) {
		t.Fatal("decompressed static asset mismatch")
	}
}

func TestServerHardenR269CreateRoomClassifyJoinAndPlayerSession(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		err  error
		want int
	}{
		{sheets.ErrCSVTooLarge, http.StatusRequestEntityTooLarge},
		{sheets.ErrOAuthTokenExpired, http.StatusUnauthorized},
		{sheets.ErrSheetForbidden, http.StatusUnprocessableEntity},
		{sheets.ErrPublicSheetAuthGate, http.StatusUnprocessableEntity},
		{&url.Error{Op: "Get", URL: "https://example.test", Err: errors.New("boom")}, http.StatusBadGateway},
		{context.DeadlineExceeded, http.StatusBadGateway},
		{context.Canceled, http.StatusBadGateway},
		{errors.New("generic validation error"), http.StatusUnprocessableEntity},
	} {
		if got, _ := classifySheetLoadError(tc.err); got != tc.want {
			t.Errorf("classifySheetLoadError(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}

	signer, err := auth.NewSigner("r269-server-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	createHandler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://app.example.test")

	// Unsupported / malformed Content-Type -> 415.
	for _, ct := range []string{"text/plain", "application/json; =bad"} {
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		createHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("ct=%q: expected 415, got %d", ct, rec.Code)
		}
	}

	// Oversized sheet_url -> 400; unsafe google_access_token -> 401.
	reqLongURL := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"sheet_url":"`+strings.Repeat("a", maxSheetURLLen+1)+`"}`))
	reqLongURL.Header.Set("Content-Type", "application/json")
	recLongURL := httptest.NewRecorder()
	createHandler.ServeHTTP(recLongURL, reqLongURL)
	if recLongURL.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for long sheet_url, got %d", recLongURL.Code)
	}
	reqBadTok := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"sheet_url":"https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz","google_access_token":"bad tok"}`))
	reqBadTok.Header.Set("Content-Type", "application/json")
	recBadTok := httptest.NewRecorder()
	createHandler.ServeHTTP(recBadTok, reqBadTok)
	if recBadTok.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsafe picker token, got %d", recBadTok.Code)
	}

	// Demo with oversized lang + practice_count clamped to 2 -> 7 questions (5 demo + 2 warm-up).
	reqDemo := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true,"lang":"`+strings.Repeat("x", maxLangLen+5)+`","practice_count":99}`))
	reqDemo.Header.Set("Content-Type", "application/json")
	recDemo := httptest.NewRecorder()
	createHandler.ServeHTTP(recDemo, reqDemo)
	if recDemo.Code != http.StatusCreated {
		t.Fatalf("expected 201 for demo create, got %d body=%s", recDemo.Code, recDemo.Body.String())
	}
	var demoResp struct {
		RoomCode      string `json:"room_code"`
		QuestionCount int    `json:"question_count"`
	}
	if err := json.Unmarshal(recDemo.Body.Bytes(), &demoResp); err != nil || demoResp.QuestionCount != 7 {
		t.Fatalf("expected 7 questions (5+2 clamped), got %+v err=%v", demoResp, err)
	}

	// JSON `csv` alias creates room cleanly.
	reqCSV := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"csv":"question,correct_answer\nQ1,A1\n","title":"Alias Quiz"}`))
	reqCSV.Header.Set("Content-Type", "application/json")
	recCSV := httptest.NewRecorder()
	createHandler.ServeHTTP(recCSV, reqCSV)
	if recCSV.Code != http.StatusCreated || !strings.Contains(recCSV.Body.String(), "Alias Quiz") {
		t.Fatalf("expected 201 for csv alias, got %d body=%s", recCSV.Code, recCSV.Body.String())
	}

	// Multipart non-integer default_time_sec -> 422; valid multipart with quoted title -> 201.
	var badMP bytes.Buffer
	mwBad := multipart.NewWriter(&badMP)
	_ = mwBad.WriteField("questions_csv", "question,correct_answer\nQ1,A1\n")
	_ = mwBad.WriteField("default_time_sec", "abc")
	_ = mwBad.Close()
	reqBadMP := httptest.NewRequest(http.MethodPost, "/api/rooms", &badMP)
	reqBadMP.Header.Set("Content-Type", mwBad.FormDataContentType())
	recBadMP := httptest.NewRecorder()
	createHandler.ServeHTTP(recBadMP, reqBadMP)
	if recBadMP.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for non-integer multipart default_time_sec, got %d", recBadMP.Code)
	}

	var okMP bytes.Buffer
	mwOK := multipart.NewWriter(&okMP)
	_ = mwOK.WriteField("questions_csv", "question,correct_answer\nQ1,A1\n")
	_ = mwOK.WriteField("title", `Quiz, "Quoted"`)
	_ = mwOK.WriteField("default_time_sec", "12")
	_ = mwOK.Close()
	reqOKMP := httptest.NewRequest(http.MethodPost, "/api/rooms", &okMP)
	reqOKMP.Header.Set("Content-Type", mwOK.FormDataContentType())
	recOKMP := httptest.NewRecorder()
	createHandler.ServeHTTP(recOKMP, reqOKMP)
	if recOKMP.Code != http.StatusCreated {
		t.Fatalf("expected 201 for valid multipart create, got %d body=%s", recOKMP.Code, recOKMP.Body.String())
	}

	// Join & PlayerSession lifecycle.
	joinHandler := handleJoinRoom(hub, signer)
	sessHandler := handleGetPlayerSession(hub, signer)
	code := demoResp.RoomCode

	// 404 missing room.
	reqMiss := httptest.NewRequest(http.MethodPost, "/api/rooms/NOPE/join", strings.NewReader(`{"name":"P1"}`))
	reqMiss.SetPathValue("code", "NOPE")
	recMiss := httptest.NewRecorder()
	joinHandler.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing room join, got %d", recMiss.Code)
	}

	// 415 bad Content-Type, 413 oversized body, 400 invalid JSON.
	for _, tc := range []struct {
		ct   string
		body string
		want int
	}{
		{"text/plain", `{"name":"P1"}`, http.StatusUnsupportedMediaType},
		{"application/json", `{"name":"` + strings.Repeat("a", 5000) + `"}`, http.StatusRequestEntityTooLarge},
		{"application/json", `{bad`, http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/rooms/"+code+"/join", strings.NewReader(tc.body))
		req.SetPathValue("code", code)
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		joinHandler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("join ct=%q want=%d got=%d", tc.ct, tc.want, rec.Code)
		}
	}

	// New join -> 201, reclaim with cookie -> 200.
	reqJoin := httptest.NewRequest(http.MethodPost, "/api/rooms/"+code+"/join", strings.NewReader(`{"name":"Team One"}`))
	reqJoin.SetPathValue("code", code)
	reqJoin.Header.Set("Content-Type", "application/json")
	recJoin := httptest.NewRecorder()
	joinHandler.ServeHTTP(recJoin, reqJoin)
	if recJoin.Code != http.StatusCreated || !strings.Contains(recJoin.Body.String(), `"reclaimed":false`) {
		t.Fatalf("expected 201 new join, got %d body=%s", recJoin.Code, recJoin.Body.String())
	}
	var playerCookie *http.Cookie
	for _, c := range recJoin.Result().Cookies() {
		if c.Name == auth.PlayerCookieName {
			playerCookie = c
		}
	}
	if playerCookie == nil {
		t.Fatal("missing player cookie on join")
	}
	reqReclaim := httptest.NewRequest(http.MethodPost, "/api/rooms/"+code+"/join", strings.NewReader(`{"name":"Team One"}`))
	reqReclaim.SetPathValue("code", code)
	reqReclaim.Header.Set("Content-Type", "application/json")
	reqReclaim.AddCookie(playerCookie)
	recReclaim := httptest.NewRecorder()
	joinHandler.ServeHTTP(recReclaim, reqReclaim)
	if recReclaim.Code != http.StatusOK || !strings.Contains(recReclaim.Body.String(), `"reclaimed":true`) {
		t.Fatalf("expected 200 reclaimed join, got %d body=%s", recReclaim.Code, recReclaim.Body.String())
	}

	// PlayerSession: missing room -> 404, no cookie / host cookie / cross-room cookie -> active:false, valid -> active:true.
	reqSessMiss := httptest.NewRequest(http.MethodGet, "/api/rooms/NOPE/session", nil)
	reqSessMiss.SetPathValue("code", "NOPE")
	recSessMiss := httptest.NewRecorder()
	sessHandler.ServeHTTP(recSessMiss, reqSessMiss)
	if recSessMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing room session, got %d", recSessMiss.Code)
	}
	for _, cookieVal := range []string{"", signer.SignHost(code), signer.SignPlayer("OTHER", "p1")} {
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+code+"/session", nil)
		req.SetPathValue("code", code)
		if cookieVal != "" {
			req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: cookieVal})
		}
		rec := httptest.NewRecorder()
		sessHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"active":false`) {
			t.Fatalf("expected active:false for cookie %q, got %d %s", cookieVal, rec.Code, rec.Body.String())
		}
	}
	reqSessOK := httptest.NewRequest(http.MethodGet, "/api/rooms/"+code+"/session", nil)
	reqSessOK.SetPathValue("code", code)
	reqSessOK.AddCookie(playerCookie)
	recSessOK := httptest.NewRecorder()
	sessHandler.ServeHTTP(recSessOK, reqSessOK)
	if recSessOK.Code != http.StatusOK || !strings.Contains(recSessOK.Body.String(), `"active":true`) {
		t.Fatalf("expected active:true, got %d %s", recSessOK.Code, recSessOK.Body.String())
	}
}

func TestServerHardenR269AuthMeHostAuthSecurityHeadersAndTracker(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r269-auth-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	// handleAuthMe with IAP not required exposes picker config; with IAP required and missing header hides email & picker.
	picker := pickerConfig{ClientID: "cid", APIKey: "dummy-key-val", AppID: "12345"}
	recOpen := httptest.NewRecorder()
	handleAuthMe(nil, nil, picker, "https://host.example.test").ServeHTTP(recOpen, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
	if recOpen.Code != http.StatusOK || !strings.Contains(recOpen.Body.String(), `"picker_configured":true`) {
		t.Fatalf("unexpected open auth/me: %d %s", recOpen.Code, recOpen.Body.String())
	}
	iapReq := auth.NewIAPVerifier(auth.IAPConfig{Required: true, Audience: "/projects/1/apps/a"})
	recLocked := httptest.NewRecorder()
	handleAuthMe(iapReq, nil, picker, "https://host.example.test").ServeHTTP(recLocked, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
	if recLocked.Code != http.StatusOK || !strings.Contains(recLocked.Body.String(), `"picker_configured":false`) || !strings.Contains(recLocked.Body.String(), `"authenticated":false`) {
		t.Fatalf("unexpected locked auth/me: %d %s", recLocked.Code, recLocked.Body.String())
	}

	// authenticateHostRequest precedence.
	hTok := signer.SignHost("AB12")
	pTok := signer.SignPlayer("AB12", "p1")
	rLower := httptest.NewRequest(http.MethodGet, "/", nil)
	rLower.Header.Set("Authorization", "bearer "+hTok)
	if st, ok := authenticateHostRequest(rLower, signer, "AB12"); !ok || st != http.StatusOK {
		t.Fatalf("expected lowercase bearer host accepted, got %d %v", st, ok)
	}
	rBoth := httptest.NewRequest(http.MethodGet, "/", nil)
	rBoth.Header.Set("Authorization", "Bearer "+pTok)
	rBoth.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hTok})
	if st, ok := authenticateHostRequest(rBoth, signer, "AB12"); !ok || st != http.StatusOK {
		t.Fatalf("expected valid host cookie to succeed despite player bearer, got %d %v", st, ok)
	}
	rPlayerInHost := httptest.NewRequest(http.MethodGet, "/", nil)
	rPlayerInHost.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: pTok})
	if st, ok := authenticateHostRequest(rPlayerInHost, signer, "AB12"); ok || st != http.StatusForbidden {
		t.Fatalf("expected 403 for player token in host cookie, got %d %v", st, ok)
	}
	rEmptyBearer := httptest.NewRequest(http.MethodGet, "/", nil)
	rEmptyBearer.Header.Set("Authorization", "Bearer   ")
	if st, ok := authenticateHostRequest(rEmptyBearer, signer, "AB12"); ok || st != http.StatusUnauthorized {
		t.Fatalf("expected 401 for empty Bearer, got %d %v", st, ok)
	}

	// securityHeadersMiddleware: setHeaderOnce picks last non-empty, strips HSTS on HTTP, preserves Hijacker & 101 passthrough.
	mw := securityHeadersMiddleware("default-src 'self'", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/multi":
			w.Header().Add("X-Frame-Options", "SAMEORIGIN")
			w.Header().Add("X-Frame-Options", "DENY")
			w.Header().Add("X-Frame-Options", "   ")
			w.Header().Set("Strict-Transport-Security", "max-age=1")
			w.WriteHeader(http.StatusOK)
		case "/ws":
			if r.URL.Query().Get("ok") == "1" {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Error("expected http.Hijacker preserved on WS route")
					return
				}
				_, _, _ = hj.Hijack()
				w.WriteHeader(http.StatusSwitchingProtocols)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	recMulti := httptest.NewRecorder()
	mw.ServeHTTP(recMulti, httptest.NewRequest(http.MethodGet, "http://app.example.test/multi", nil))
	if got := recMulti.Header().Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
		t.Fatalf("expected single last non-empty X-Frame-Options DENY, got %v", got)
	}
	if recMulti.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("expected HSTS stripped on HTTP request")
	}

	wsRejReq := httptest.NewRequest(http.MethodGet, "https://app.example.test/ws", nil)
	wsRejReq.RemoteAddr = "127.0.0.1:1234"
	wsRejReq.Header.Set("X-Forwarded-Proto", "https")
	wsRejReq.Header.Set("Upgrade", "websocket")
	wsRejReq.Header.Set("Connection", "Upgrade")
	wsRejRec := httptest.NewRecorder()
	mw.ServeHTTP(wsRejRec, wsRejReq)
	if wsRejRec.Code != http.StatusUnauthorized || wsRejRec.Header().Get("Cache-Control") != "no-store" || wsRejRec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("unexpected rejected WS headers: code=%d cc=%q hsts=%q", wsRejRec.Code, wsRejRec.Header().Get("Cache-Control"), wsRejRec.Header().Get("Strict-Transport-Security"))
	}

	wsOKReq := httptest.NewRequest(http.MethodGet, "http://app.example.test/ws?ok=1", nil)
	wsOKReq.Header.Set("Upgrade", "websocket")
	wsOKReq.Header.Set("Connection", "Upgrade")
	hjRec := &r269HijackRecorder{ResponseRecorder: httptest.NewRecorder()}
	mw.ServeHTTP(hjRec, wsOKReq)
	if !hjRec.hijacked || hjRec.Code != http.StatusSwitchingProtocols || hjRec.Header().Get("Cache-Control") != "" {
		t.Fatalf("unexpected 101 passthrough: hijacked=%v code=%d cc=%q", hjRec.hijacked, hjRec.Code, hjRec.Header().Get("Cache-Control"))
	}

	// wsConnTracker limits & floor at 0.
	limitZero := int32(0)
	unlim := &wsConnTracker{limit: &limitZero}
	if !unlim.acquire() {
		t.Fatal("limit 0 should be unlimited")
	}
	limitTwo := int32(2)
	tr := &wsConnTracker{limit: &limitTwo}
	if !tr.acquire() || !tr.acquire() || tr.acquire() {
		t.Fatal("expected tracker cap at 2")
	}
	tr.release()
	tr.release()
	tr.release()
	if tr.active.Load() != 0 {
		t.Fatalf("expected active floor at 0, got %d", tr.active.Load())
	}

	// sanitizeCSVCell & sanitizeFilenameCode.
	if got := sanitizeCSVCell("\u200b\uff1d1+1"); got != "'\u200b\uff1d1+1" {
		t.Fatalf("expected leading Cf + fullwidth equals neutralized, got %q", got)
	}
	if got := sanitizeCSVCell("\u200bsafe"); got != "\u200bsafe" {
		t.Fatalf("expected safe text untouched, got %q", got)
	}
	if got := sanitizeFilenameCode(`ab"cd-123` + strings.Repeat("Z", 40)); len(got) != 32 || strings.ContainsAny(got, `"ab-`) {
		t.Fatalf("unexpected sanitizeFilenameCode: %q", got)
	}
	if got := sanitizeFilenameCode("lowercase-only"); got != "ROOM" {
		t.Fatalf("expected ROOM default, got %q", got)
	}
}

func TestServerHardenR269ConcurrentHandlersLimiterAndTrackerRace(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r269-conc-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	handler := buildAppHandler(http.NewServeMux(), hub, signer, nil, nil, nil, "http://localhost:8080", "", nil, "", "")
	limiter := newIPRateLimiterWithCap(5, time.Minute, 16)
	limit := int32(4)
	tracker := &wsConnTracker{limit: &limit}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				rec1 := httptest.NewRecorder()
				handler.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code, nil))
				if rec1.Code != http.StatusOK {
					t.Errorf("GET room status=%d", rec1.Code)
				}

				reqExp := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
				reqExp.RemoteAddr = "198.51.100." + string(rune('1'+id)) + ":1234"
				reqExp.Header.Set("Authorization", "Bearer "+hostTok)
				recExp := httptest.NewRecorder()
				handler.ServeHTTP(recExp, reqExp)
				if recExp.Code != http.StatusOK && recExp.Code != http.StatusTooManyRequests {
					t.Errorf("export.csv status=%d", recExp.Code)
				}

				recMe := httptest.NewRecorder()
				handler.ServeHTTP(recMe, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
				if recMe.Code != http.StatusOK {
					t.Errorf("auth/me status=%d", recMe.Code)
				}

				_ = limiter.Allow("198.51.100." + string(rune('1'+(id+i)%9)))
				if tracker.acquire() {
					tracker.release()
				}
			}
		}(g)
	}
	wg.Wait()
}
