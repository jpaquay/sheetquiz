package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestHandleCreateRoomValidationAndErrorPaths(t *testing.T) {
	hub := game.NewHubWithMaxRooms(5*time.Minute, time.Minute, 1)
	defer hub.Close()
	signer, err := auth.NewSigner("test-session-secret-0123456789abcdef")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	iapOff := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	iapOn := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/test",
		AdminEmails: auth.ParseAdminEmails("admin@example.com"),
	})

	handler := handleCreateRoom(hub, signer, iapOff, nil, pickerConfig{}, "https://quiz.example.com")
	iapHandler := handleCreateRoom(hub, signer, iapOn, nil, pickerConfig{}, "https://quiz.example.com")

	// IAP required without assertion header -> 401.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
	iapHandler(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("IAP missing header status = %d, want 401", rec.Code)
	}

	// Malformed JSON -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{invalid`))
	req.Header.Set("Content-Type", "application/json")
	handler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON status = %d, want 400", rec.Code)
	}

	// Oversized JSON body -> 413.
	rec = httptest.NewRecorder()
	huge := `{"questions_csv":"` + strings.Repeat("a", maxCreateRoomBodyBytes+64) + `"}`
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(huge))
	req.Header.Set("Content-Type", "application/json")
	handler(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON status = %d, want 413", rec.Code)
	}

	// Missing both sheet_url and questions_csv -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{}`))
	handler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty payload status = %d, want 400", rec.Code)
	}

	// Invalid CSV rows -> 422.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"csv":"question,correct_option\n"}`))
	handler(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("header-only csv status = %d, want 422", rec.Code)
	}

	// Invalid multipart default_time_sec -> 422.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("questions", "question,option_a,option_b,correct_option\nQ?,A,B,A\n")
	_ = mw.WriteField("default_time_sec", "not-an-int")
	_ = mw.Close()
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", &mp)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	handler(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid multipart default_time_sec status = %d, want 422", rec.Code)
	}

	// Invalid picker bearer token fails closed locally -> 401 google_picker_token_expired.
	rec = httptest.NewRecorder()
	body := `{"sheet_url":"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms","google_access_token":"bad token with space"}`
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(body))
	handler(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "google_picker_token_expired") {
		t.Fatalf("invalid picker token got status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Valid create fills maxRooms=1 and clamps practice_count > 2 to 2.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true,"practice_count":9,"lang":"en"}`))
	handler(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid demo create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		RoomCode      string `json:"room_code"`
		QuestionCount int    `json:"question_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created room: %v", err)
	}
	wantCount := len(sheets.DemoQuizForLang("en").Questions) + 2
	if created.QuestionCount != wantCount {
		t.Fatalf("practice_count clamp got question_count=%d, want %d", created.QuestionCount, wantCount)
	}

	// Second room hits ErrTooManyRooms -> 503 with Retry-After.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
	handler(rec, req)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "10" {
		t.Fatalf("full hub got status=%d Retry-After=%q, want 503/10", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestHandleJoinSessionExportAndWSGuards(t *testing.T) {
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("test-session-secret-0123456789abcdef")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	joinHandler := handleJoinRoom(hub, signer)
	sessHandler := handleGetPlayerSession(hub, signer)
	exportHandler := handleExportRoomCSV(hub, signer)

	// handleJoinRoom: missing room -> 404.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rooms/ZZZZZZ/join", strings.NewReader(`{"name":"Alice"}`))
	req.SetPathValue("code", "ZZZZZZ")
	joinHandler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("join missing room status = %d, want 404", rec.Code)
	}

	// handleJoinRoom: malformed JSON -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{bad`))
	req.SetPathValue("code", room.Code)
	joinHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("join malformed JSON status = %d, want 400", rec.Code)
	}

	// handleJoinRoom: oversized body (> 4 KiB) -> 413.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"`+strings.Repeat("x", 5000)+`"}`))
	req.SetPathValue("code", room.Code)
	joinHandler(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("join oversized status = %d, want 413", rec.Code)
	}

	// handleJoinRoom: empty nickname -> 400.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"   "}`))
	req.SetPathValue("code", room.Code)
	joinHandler(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("join empty name status = %d, want 400", rec.Code)
	}

	// handleJoinRoom: room full -> 409.
	room.SetMaxPlayers(1)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Alice"}`))
	req.SetPathValue("code", room.Code)
	joinHandler(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("join Alice status = %d, want 201", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Bob"}`))
	req.SetPathValue("code", room.Code)
	joinHandler(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("join full room status = %d, want 409", rec.Code)
	}

	// handleGetPlayerSession: missing room -> 404, bad/host cookie -> active:false.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZZZ/session", nil)
	req.SetPathValue("code", "ZZZZZZ")
	sessHandler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("session missing room status = %d, want 404", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
	req.SetPathValue("code", room.Code)
	req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignHost(room.Code)})
	sessHandler(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"active":false`) {
		t.Fatalf("session with host cookie got status=%d body=%s", rec.Code, rec.Body.String())
	}

	// handleExportRoomCSV: unauthenticated 401, player role 403, stopped room 410.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	req.SetPathValue("code", room.Code)
	exportHandler(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("export no auth status = %d, want 401", rec.Code)
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	req.SetPathValue("code", room.Code)
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: signer.SignPlayer(room.Code, "p1")})
	exportHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("export player role status = %d, want 403", rec.Code)
	}
	room.Stop()
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	req.SetPathValue("code", room.Code)
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: signer.SignHost(room.Code)})
	exportHandler(rec, req)
	if rec.Code != http.StatusGone {
		t.Fatalf("export stopped room status = %d, want 410", rec.Code)
	}

	// handleWS guards: disallowed origin (403), missing room (404), unauthorized (401), tracker full (503).
	var limit int32 = 1
	tracker := &wsConnTracker{limit: &limit}
	wsHandler := handleWS(hub, signer, []string{"quiz.example.com"}, tracker)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil)
	req.Header.Set("Origin", "https://evil.example.org")
	wsHandler(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("WS bad origin status = %d, want 403", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ws?room=NOPE00", nil)
	req.Header.Set("Origin", "https://quiz.example.com")
	wsHandler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("WS missing room status = %d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil)
	req.Header.Set("Origin", "https://quiz.example.com")
	wsHandler(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("WS unauthorized status = %d, want 401", rec.Code)
	}

	if !tracker.acquire() {
		t.Fatal("expected first tracker acquire to succeed")
	}
	if tracker.acquire() {
		t.Fatal("expected second tracker acquire to fail at limit=1")
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code, nil)
	req.Header.Set("Origin", "https://quiz.example.com")
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: signer.SignHost(room.Code)})
	wsHandler(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("WS tracker full status = %d, want 503", rec.Code)
	}
	tracker.release()

	// Proxy strips X-SheetQuiz-* headers and enforces IAP when required.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-SheetQuiz-Proxy-Auth") != "" {
			t.Error("expected X-SheetQuiz-Proxy-Auth stripped")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	proxyHandler := newHostProxyHandlerWithTransport(target, auth.NewIAPVerifier(auth.IAPConfig{Required: false}), nil, nil)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	req.Header.Set("X-SheetQuiz-Proxy-Auth", "spoofed")
	proxyHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status = %d, want 200", rec.Code)
	}

	iapProxy := newHostProxyHandlerWithTransport(target, auth.NewIAPVerifier(auth.IAPConfig{Required: true}), nil, nil)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	iapProxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("IAP proxy without token status = %d, want 401", rec.Code)
	}
}
