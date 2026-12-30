package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestLoadConfigDefaultsAndOverrides(t *testing.T) {
	t.Setenv("PORT", "")
	t.Setenv("ROOM_TTL", "")
	t.Setenv("IAP_REQUIRED", "")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "")
	t.Setenv("GOOGLE_PICKER_CLIENT_ID", "")
	t.Setenv("GA_MEASUREMENT_ID", "")
	t.Setenv("GA_COOKIE_DOMAIN", "")

	cfg := loadConfig()
	if cfg.port != "8080" {
		t.Fatalf("default port = %q, want 8080", cfg.port)
	}
	if cfg.roomTTL != 30*time.Minute {
		t.Fatalf("default roomTTL = %v, want 30m", cfg.roomTTL)
	}
	if cfg.iapRequired {
		t.Fatal("default iapRequired should be false")
	}

	t.Setenv("PORT", "9090")
	t.Setenv("ROOM_TTL", "12m")
	t.Setenv("IAP_REQUIRED", "true")
	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "oauth-client-id")
	t.Setenv("GOOGLE_PICKER_CLIENT_ID", "")
	t.Setenv("GOOGLE_PICKER_API_KEY", "picker-key")
	t.Setenv("GOOGLE_PICKER_APP_ID", "12345")

	cfg = loadConfig()
	if cfg.port != "9090" {
		t.Fatalf("port = %q, want 9090", cfg.port)
	}
	if cfg.roomTTL != 12*time.Minute {
		t.Fatalf("roomTTL = %v, want 12m", cfg.roomTTL)
	}
	if !cfg.iapRequired {
		t.Fatal("expected iapRequired=true")
	}
	if cfg.picker.ClientID != "oauth-client-id" {
		t.Fatalf("picker.ClientID fallback = %q, want oauth-client-id", cfg.picker.ClientID)
	}
}

func TestParseCreateRoomMultipartBranches(t *testing.T) {
	// Invalid multipart body.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader("not-multipart"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
	if _, status, err := parseCreateRoomMultipart(rec, req); err == nil || status != http.StatusBadRequest {
		t.Fatalf("invalid multipart got status=%d err=%v, want 400", status, err)
	}

	// Oversized multipart body (> maxCreateRoomBodyBytes).
	rec = httptest.NewRecorder()
	var bigBuf bytes.Buffer
	bigMW := multipart.NewWriter(&bigBuf)
	fw, err := bigMW.CreateFormFile("questions", "huge.csv")
	if err != nil {
		t.Fatalf("CreateFormFile huge: %v", err)
	}
	_, _ = fw.Write(bytes.Repeat([]byte("a"), maxCreateRoomBodyBytes+1024))
	_ = bigMW.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", &bigBuf)
	req.Header.Set("Content-Type", bigMW.FormDataContentType())
	if _, status, err := parseCreateRoomMultipart(rec, req); err == nil || status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized multipart got status=%d err=%v, want 413", status, err)
	}

	// Valid multipart with file upload, form field meta, invalid default_time_sec.
	buildMultipart := func(fields map[string]string, fileField, fileName, fileBody string) *http.Request {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if fileField != "" {
			fw, err := mw.CreateFormFile(fileField, fileName)
			if err != nil {
				t.Fatalf("CreateFormFile: %v", err)
			}
			_, _ = fw.Write([]byte(fileBody))
		}
		for k, v := range fields {
			_ = mw.WriteField(k, v)
		}
		_ = mw.Close()
		r := httptest.NewRequest(http.MethodPost, "/api/rooms", &buf)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		return r
	}

	rec = httptest.NewRecorder()
	req = buildMultipart(map[string]string{"default_time_sec": "abc"}, "questions", "q.csv", "prompt,a,b,correct\nQ,1,2,1\n")
	if _, status, err := parseCreateRoomMultipart(rec, req); err == nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid default_time_sec got status=%d err=%v, want 422", status, err)
	}

	rec = httptest.NewRecorder()
	req = buildMultipart(map[string]string{
		"meta":             "title,default_time_sec\nTest,20\n",
		"title":            "Override Title",
		"scoring_mode":     "standard",
		"default_time_sec": "20",
		"sheet_url":        "https://docs.google.com/spreadsheets/d/abc/edit",
		"lang":             "en",
		"demo":             "true",
		"wait_for_read":    "true",
		"practice_count":   "2",
	}, "questions", "q.csv", "prompt,a,b,correct\nQ,1,2,1\n")
	parsed, status, err := parseCreateRoomMultipart(rec, req)
	if err != nil || status != 0 {
		t.Fatalf("valid multipart failed: status=%d err=%v", status, err)
	}
	if parsed.WaitForRead == nil || !*parsed.WaitForRead {
		t.Fatal("expected WaitForRead=true")
	}
	if parsed.PracticeCount != 2 || !parsed.Demo || parsed.DefaultTimeSec != 20 {
		t.Fatalf("unexpected parsed fields: %+v", parsed)
	}

	// Oversized questions file (> sheets.MaxCSVBytes) returns 413.
	rec = httptest.NewRecorder()
	req = buildMultipart(nil, "questions", "big.csv", strings.Repeat("a", int(sheets.MaxCSVBytes)+1))
	if _, status, err := parseCreateRoomMultipart(rec, req); err == nil || status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized file got status=%d err=%v, want 413", status, err)
	}
}

func TestHandleCreateGetSessionAndExportBranches(t *testing.T) {
	hub := game.NewHub(30*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("test-secret-for-unit-tests-1234567890")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	iapNoReq := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	iapReq := auth.NewIAPVerifier(auth.IAPConfig{Required: true, Audience: "test-aud"})

	// IAP required without assertion -> 401.
	createIAP := handleCreateRoom(hub, signer, iapReq, nil, pickerConfig{}, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
	createIAP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("IAP required status = %d, want 401", rec.Code)
	}

	create := handleCreateRoom(hub, signer, iapNoReq, nil, pickerConfig{}, "")

	// Invalid JSON -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{invalid`))
	create(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid JSON status = %d, want 400", rec.Code)
	}

	// Oversized JSON -> 413.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"csv":"`+strings.Repeat("x", maxCreateRoomBodyBytes+10)+`"}`))
	create(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON status = %d, want 413", rec.Code)
	}

	// Missing sheet_url and questions_csv -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{}`))
	create(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing source status = %d, want 400", rec.Code)
	}

	// Invalid CSV -> 422.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"csv":"only,one,col"}`))
	create(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid CSV status = %d, want 422", rec.Code)
	}

	// Demo room with wait_for_read + practice_count > 2 (clamped) -> 201.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true,"wait_for_read":true,"practice_count":5,"lang":"en"}`))
	create(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("demo create status = %d body=%s, want 201", rec.Code, rec.Body.String())
	}
	var created struct {
		RoomCode  string `json:"room_code"`
		HostToken string `json:"host_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}

	// handleGetRoom: 404, 200, and 410 (closed room).
	getRoom := handleGetRoom(hub)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZ", nil)
	req.SetPathValue("code", "ZZZZ")
	getRoom(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing room status = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode, nil)
	req.SetPathValue("code", created.RoomCode)
	getRoom(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("existing room status = %d, want 200", rec.Code)
	}

	// handleGetPlayerSession: 404, no cookie, bad cookie, unknown player, valid player.
	getSession := handleGetPlayerSession(hub, signer)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZ/session", nil)
	req.SetPathValue("code", "ZZZZ")
	getSession(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing room session status = %d, want 404", rec.Code)
	}

	checkActive := func(tok string) bool {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/session", nil)
		req.SetPathValue("code", created.RoomCode)
		if tok != "" {
			req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: tok})
		}
		getSession(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("session status = %d, want 200", rec.Code)
		}
		var body struct {
			Active bool `json:"active"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("unmarshal session: %v", err)
		}
		return body.Active
	}
	if checkActive("") {
		t.Fatal("expected inactive with no cookie")
	}
	if checkActive("bad-token") {
		t.Fatal("expected inactive with bad cookie")
	}
	if checkActive(signer.SignPlayer(created.RoomCode, "nonexistent-id")) {
		t.Fatal("expected inactive for unknown player")
	}

	room, ok := hub.GetRoom(created.RoomCode)
	if !ok {
		t.Fatal("expected created room in hub")
	}
	player, err := room.JoinPlayer(context.Background(), "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	if !checkActive(signer.SignPlayer(created.RoomCode, player.ID)) {
		t.Fatal("expected active session for valid player cookie")
	}

	// handleExportRoomCSV: 401, 403, 404, 410 (closed room).
	exportCSV := handleExportRoomCSV(hub, signer)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	req.SetPathValue("code", created.RoomCode)
	exportCSV(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth export status = %d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	req.SetPathValue("code", created.RoomCode)
	req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(created.RoomCode, player.ID)})
	exportCSV(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("player export status = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZ/export.csv", nil)
	req.SetPathValue("code", "ZZZZ")
	req.Header.Set("Authorization", "Bearer "+signer.SignHost("ZZZZ"))
	exportCSV(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing export status = %d, want 404", rec.Code)
	}

	// Stop the room actor to hit ErrRoomClosed -> 410 on both getRoom and exportCSV.
	room.Stop()
	<-room.Done()

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode, nil)
	req.SetPathValue("code", created.RoomCode)
	getRoom(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("closed room get status = %d, want 410", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+created.RoomCode+"/export.csv", nil)
	req.SetPathValue("code", created.RoomCode)
	req.Header.Set("Authorization", "Bearer "+created.HostToken)
	exportCSV(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("closed room export status = %d, want 410", rec.Code)
	}
}

func TestResponseWritersRateLimitStaticAndWSOriginHelpers(t *testing.T) {
	// securityHeadersResponseWriter Flush and Unwrap.
	base := httptest.NewRecorder()
	sw := &securityHeadersResponseWriter{ResponseWriter: base, csp: "default-src 'self'", isHTTPS: true}
	if sw.Unwrap() != base {
		t.Fatal("securityHeadersResponseWriter.Unwrap mismatch")
	}
	sw.Flush()
	if base.Header().Get("Content-Security-Policy") != "default-src 'self'" {
		t.Fatalf("missing CSP after Flush: %q", base.Header().Get("Content-Security-Policy"))
	}

	// cacheStatusWriter Write and Unwrap.
	base2 := httptest.NewRecorder()
	cw := &cacheStatusWriter{ResponseWriter: base2, publicVal: "public, max-age=60"}
	if cw.Unwrap() != base2 {
		t.Fatal("cacheStatusWriter.Unwrap mismatch")
	}
	if _, err := cw.Write([]byte("ok")); err != nil {
		t.Fatalf("cw.Write: %v", err)
	}
	if base2.Header().Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("Cache-Control = %q, want public, max-age=60", base2.Header().Get("Cache-Control"))
	}

	// gzipResponseWriter Write (compressed), Flush, Unwrap, close.
	base3 := httptest.NewRecorder()
	gw := &gzipResponseWriter{ResponseWriter: base3}
	if gw.Unwrap() != base3 {
		t.Fatal("gzipResponseWriter.Unwrap mismatch")
	}
	gw.Header().Set("Content-Type", "application/json")
	if _, err := gw.Write([]byte(`{"hello":"world"}`)); err != nil {
		t.Fatalf("gw.Write: %v", err)
	}
	gw.Flush()
	gw.close()
	if base3.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", base3.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(base3.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decoded) != `{"hello":"world"}` {
		t.Fatalf("decoded gzip = %q err=%v", string(decoded), err)
	}

	// newIPRateLimiterWithCap defaults when maxBuckets <= 0.
	lim := newIPRateLimiterWithCap(1, time.Minute, 0)
	if lim.maxBuckets != defaultMaxRateLimitBuckets {
		t.Fatalf("maxBuckets = %d, want %d", lim.maxBuckets, defaultMaxRateLimitBuckets)
	}

	// globalRateLimitMiddleware allows within burst and returns 429 after exhaustion.
	h := globalRateLimitMiddleware(lim, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("first global request status = %d, want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "5" {
		t.Fatalf("exhausted global request status=%d Retry-After=%q, want 429/5", rec.Code, rec.Header().Get("Retry-After"))
	}

	// wsConnTracker.release handles nil and non-nil safely.
	var nilTracker *wsConnTracker
	nilTracker.release()
	limit := int32(2)
	tr := &wsConnTracker{limit: &limit}
	if !tr.acquire() {
		t.Fatal("expected acquire to succeed")
	}
	tr.release()
	if tr.active.Load() != 0 {
		t.Fatalf("active = %d, want 0", tr.active.Load())
	}

	// isAllowedWSOrigin edge cases.
	req := httptest.NewRequest(http.MethodGet, "/ws", nil)
	if !isAllowedWSOrigin(req, nil) {
		t.Fatal("empty origin should be allowed")
	}
	req.Header.Set("Origin", "ftp://example.com")
	if isAllowedWSOrigin(req, []string{"example.com"}) {
		t.Fatal("non-http origin scheme should be rejected")
	}
	req.Header.Set("Origin", "https://sub.example.com")
	if !isAllowedWSOrigin(req, []string{"*.example.com"}) {
		t.Fatal("wildcard pattern should allow subdomain")
	}

	// staticAssetStore.handleFS serves index on "/" and falls back for unknown files.
	fs := fstest.MapFS{"hello.txt": {Data: []byte("hi")}}
	store := buildStaticAssetStore([]byte("<html>index</html>"), fs)
	fsHandler := store.handleFS(fs)
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "index") {
		t.Fatalf("handleFS(/) status=%d body=%q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	fsHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/hello.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "hi" {
		t.Fatalf("handleFS(/hello.txt) status=%d body=%q", rec.Code, rec.Body.String())
	}
}
