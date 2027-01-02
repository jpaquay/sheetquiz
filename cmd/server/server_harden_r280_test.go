package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r280BuildMultipart(t *testing.T, fields map[string]string, files map[string][]byte) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	for k, data := range files {
		fw, err := mw.CreateFormFile(k, k+".csv")
		if err != nil {
			t.Fatalf("CreateFormFile(%s): %v", k, err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatalf("Write(%s): %v", k, err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart close: %v", err)
	}
	return mw.FormDataContentType(), &buf
}

func r280NewIAPVerifier(t *testing.T, aud string, admins string) (*auth.IAPVerifier, *ecdsa.PrivateKey, func()) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)
	jwkBody, err := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kid": "k-r280",
			"kty": "EC",
			"crv": "P-256",
			"use": "sig",
			"alg": "ES256",
			"x":   base64.RawURLEncoding.EncodeToString(xBytes),
			"y":   base64.RawURLEncoding.EncodeToString(yBytes),
		}},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwkBody)
	}))
	v := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    aud,
		AdminEmails: auth.ParseAdminEmails(admins),
		JWKURL:      srv.URL,
	})
	return v, priv, srv.Close
}

func r280SignIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, aud, email string) string {
	t.Helper()
	now := time.Now().UTC().Unix()
	hb, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": "k-r280"})
	cb, _ := json.Marshal(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   aud,
		"sub":   "sub-r280",
		"email": email,
		"iat":   now - 5,
		"exp":   now + 300,
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(unsigned))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestServerHardenR280RewriteAssetURLsAndRenderIndexHTML(t *testing.T) {
	hashes := map[string]string{
		"app.js":    "abc123",
		"empty.css": "",
	}
	in := `<script src="./app.js"></script><link href="./missing.css" rel="stylesheet"><link href="./empty.css" rel="stylesheet"><script src="./app.js?existing=1"></script><img src="./app.js#frag">`
	got := rewriteAssetURLs(in, hashes)
	if !strings.Contains(got, `src="./app.js?v=abc123"`) {
		t.Fatalf("expected hashed app.js URL, got %s", got)
	}
	if !strings.Contains(got, `href="./missing.css"`) || !strings.Contains(got, `href="./empty.css"`) {
		t.Fatalf("expected missing/empty hashes left unchanged, got %s", got)
	}
	if !strings.Contains(got, `src="./app.js?existing=1"`) || !strings.Contains(got, `src="./app.js#frag"`) {
		t.Fatalf("expected existing query/fragment URLs left unchanged, got %s", got)
	}

	// renderIndexHTML with invalid GA ID strips placeholder completely.
	htmlNoGA := string(renderIndexHTML("INVALID", "quiz.example.invalid"))
	if strings.Contains(htmlNoGA, analyticsPlaceholder) || strings.Contains(htmlNoGA, "sq-ga-id") {
		t.Fatalf("expected analytics placeholder stripped for invalid GA ID")
	}

	// renderIndexHTML with valid GA ID and valid cookie domain emits both meta tags.
	htmlGA := string(renderIndexHTML("G-TEST1234", "quiz.example.invalid"))
	if !strings.Contains(htmlGA, `<meta name="sq-ga-id" content="G-TEST1234">`) ||
		!strings.Contains(htmlGA, `<meta name="sq-ga-domain" content="quiz.example.invalid">`) ||
		!strings.Contains(htmlGA, `./analytics.js`) {
		t.Fatalf("expected GA meta tags and analytics script in rendered index.html")
	}

	// Valid GA ID with invalid cookie domain omits sq-ga-domain while keeping sq-ga-id.
	htmlGABadDom := string(renderIndexHTML("G-TEST1234", "bad host!"))
	if !strings.Contains(htmlGABadDom, `<meta name="sq-ga-id" content="G-TEST1234">`) ||
		strings.Contains(htmlGABadDom, `sq-ga-domain`) {
		t.Fatalf("expected invalid GA cookie domain omitted")
	}
}

func TestServerHardenR280HostProxyExistingTLSConfigAndMultiIAPHeader(t *testing.T) {
	var (
		hits         atomic.Int32
		gotProxyAuth string
		gotProxyJWT  string
		gotSpoof     string
		gotProto     string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		gotProxyJWT = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotSpoof = r.Header.Get("X-SheetQuiz-Role")
		gotProto = r.Header.Get("X-Forwarded-Proto")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "proxied")
	}))
	defer upstream.Close()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream: %v", err)
	}

	baseTLS := &tls.Config{
		MinVersion: tls.VersionTLS13,
		NextProtos: []string{"h2"},
	}
	base := &http.Transport{
		ForceAttemptHTTP2: true,
		TLSClientConfig:   baseTLS,
	}
	proxySecret := []byte("r280-proxy-secret-0123456789abcdef")

	// Non-IAP proxy with multiple IAPAssertionHeader values must not mint proxy auth headers.
	handler := newHostProxyHandlerWithTransport(target, nil, proxySecret, base)
	// Go's (*http.Transport).Clone invokes onceSetNextProtoDefaults (which may append "http/1.1"
	// when ForceAttemptHTTP2 is true), so verify caller config keeps "h2" and is not forced to http/1.1-only.
	if len(baseTLS.NextProtos) == 1 && baseTLS.NextProtos[0] == "http/1.1" {
		t.Fatalf("caller TLSClientConfig.NextProtos was forced to http/1.1-only: %v", baseTLS.NextProtos)
	}
	if baseTLS.NextProtos[0] != "h2" {
		t.Fatalf("caller TLSClientConfig.NextProtos lost h2: %v", baseTLS.NextProtos)
	}
	if baseTLS.MinVersion != tls.VersionTLS13 {
		t.Fatalf("caller TLSClientConfig.MinVersion was mutated")
	}

	req := httptest.NewRequest(http.MethodGet, "http://public.example.invalid/host", nil)
	req.RemoteAddr = "127.0.0.1:40000"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Add(auth.IAPAssertionHeader, "jwt-one")
	req.Header.Add(auth.IAPAssertionHeader, "jwt-two")
	req.Header.Set("X-SheetQuiz-Role", "admin")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy status = %d, want 200", rec.Code)
	}
	if gotProxyAuth != "" || gotProxyJWT != "" {
		t.Fatalf("expected no proxy assertion minted for duplicate IAP headers, got auth=%q jwt=%q", gotProxyAuth, gotProxyJWT)
	}
	if gotSpoof != "" {
		t.Fatalf("expected spoofed X-SheetQuiz-* header stripped, got %q", gotSpoof)
	}
	if gotProto != "https" {
		t.Fatalf("expected X-Forwarded-Proto=https, got %q", gotProto)
	}

	// IAP-required proxy returns 401 when missing and 403 when unauthorized email.
	const aud = "/projects/1/apps/r280"
	iap, priv, closeJWK := r280NewIAPVerifier(t, aud, "admin@example.invalid")
	defer closeJWK()
	iapHandler := newHostProxyHandlerWithTransport(target, iap, proxySecret, base)

	hitsBefore := hits.Load()
	reqMissing := httptest.NewRequest(http.MethodGet, "http://public.example.invalid/host", nil)
	reqMissing.Header.Set("X-SheetQuiz-Role", "spoof")
	recMissing := httptest.NewRecorder()
	iapHandler.ServeHTTP(recMissing, reqMissing)
	if recMissing.Code != http.StatusUnauthorized {
		t.Fatalf("missing IAP status = %d, want 401", recMissing.Code)
	}

	unauthJWT := r280SignIAPJWT(t, priv, aud, "outsider@example.invalid")
	reqUnauth := httptest.NewRequest(http.MethodGet, "http://public.example.invalid/host", nil)
	reqUnauth.Header.Set(auth.IAPAssertionHeader, unauthJWT)
	recUnauth := httptest.NewRecorder()
	iapHandler.ServeHTTP(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusForbidden {
		t.Fatalf("unauthorized IAP status = %d, want 403", recUnauth.Code)
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("upstream must not be hit on rejected IAP requests")
	}

	adminJWT := r280SignIAPJWT(t, priv, aud, "admin@example.invalid")
	reqOK := httptest.NewRequest(http.MethodGet, "http://public.example.invalid/host", nil)
	reqOK.Header.Set(auth.IAPAssertionHeader, adminJWT)
	recOK := httptest.NewRecorder()
	iapHandler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK || gotProxyAuth == "" || gotProxyJWT != adminJWT {
		t.Fatalf("expected authorized IAP proxy to sign assertion, code=%d auth=%q", recOK.Code, gotProxyAuth)
	}
}

func TestServerHardenR280CreateRoomMultipartEdgesAndSynthesizeMetaCSV(t *testing.T) {
	if got, err := synthesizeMetaCSV("  ", "", 0); err != nil || got != "" {
		t.Fatalf("expected empty synthesized meta CSV, got %q err=%v", got, err)
	}
	csvOut, err := synthesizeMetaCSV(`Quiz, "R280"`, "speed", 25)
	if err != nil {
		t.Fatalf("synthesizeMetaCSV error: %v", err)
	}
	rows, err := csv.NewReader(strings.NewReader(csvOut)).ReadAll()
	if err != nil || len(rows) != 2 || rows[1][0] != `Quiz, "R280"` || rows[1][1] != "25" || rows[1][2] != "speed" {
		t.Fatalf("unexpected synthesized CSV rows: %#v err=%v", rows, err)
	}

	signer, err := auth.NewSigner("r280-session-secret-0123456789abcdef")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	handler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.invalid")

	validQ := "type,question,option_a,option_b,correct_option\nmcq,2+2?,4,5,A\n"

	// Non-integer default_time_sec -> 422.
	ct, body := r280BuildMultipart(t, map[string]string{
		"questions":        validQ,
		"default_time_sec": "twenty",
	}, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/rooms", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad default_time_sec status = %d, want 422", rec.Code)
	}

	// Valid multipart CSV with special CSV title, wait_for_read, and practice_count clamped to 2.
	ct, body = r280BuildMultipart(t, map[string]string{
		"title":            `Team, "Alpha"`,
		"scoring_mode":     "speed",
		"default_time_sec": "15",
		"wait_for_read":    "true",
		"practice_count":   "9",
		"lang":             strings.Repeat("x", maxLangLen+5),
	}, map[string][]byte{
		"questions": []byte(validQ),
	})
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", body)
	req.Header.Set("Content-Type", ct)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("valid multipart status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		RoomCode      string `json:"room_code"`
		Title         string `json:"title"`
		QuestionCount int    `json:"question_count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.Title != `Team, "Alpha"` || created.QuestionCount != 3 {
		t.Fatalf("unexpected created room: %+v", created)
	}

	// Oversized meta file field -> 413.
	tooBig := bytes.Repeat([]byte("a"), int(sheets.MaxCSVBytes)+1)
	ct, body = r280BuildMultipart(t, map[string]string{
		"questions": validQ,
	}, map[string][]byte{
		"meta": tooBig,
	})
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", body)
	req.Header.Set("Content-Type", ct)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized meta status = %d, want 413", rec.Code)
	}

	// Invalid JSON sheet_url too long -> 400.
	longURLBody, _ := json.Marshal(map[string]any{
		"sheet_url": "https://docs.google.com/spreadsheets/d/" + strings.Repeat("a", maxSheetURLLen),
	})
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(longURLBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("overlong sheet_url status = %d, want 400", rec.Code)
	}

	// Unsafe control char in google_access_token -> 401 google_picker_token_expired.
	badTokBody, _ := json.Marshal(map[string]any{
		"sheet_url":           "https://docs.google.com/spreadsheets/d/abc123456789/edit",
		"google_access_token": "tok\r\ninjected",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(badTokBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "google_picker_token_expired") {
		t.Fatalf("unsafe picker token status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Empty sheet_url and empty questions_csv -> 400.
	req = httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty create request status = %d, want 400", rec.Code)
	}
}

func TestServerHardenR280AuthenticateHostRequestAndExportRoomCSV(t *testing.T) {
	signer, err := auth.NewSigner("r280-auth-export-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	spec := sheets.DemoQuizForLang("en")
	room, err := hub.CreateRoom(spec)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	playerTok := signer.SignPlayer(room.Code, "player-1")
	otherRoomHostTok := signer.SignHost("OTHER1")

	// Player bearer + valid host cookie falls through to host cookie (200).
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+playerTok)
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if st, ok := authenticateHostRequest(req, signer, room.Code); !ok || st != http.StatusOK {
		t.Fatalf("expected 200 when host cookie succeeds after player bearer, got st=%d ok=%v", st, ok)
	}

	// Player bearer only -> 403.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+playerTok)
	if st, ok := authenticateHostRequest(req, signer, room.Code); ok || st != http.StatusForbidden {
		t.Fatalf("expected 403 for player bearer only, got st=%d ok=%v", st, ok)
	}

	// Invalid host cookie + valid player cookie -> 403.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: otherRoomHostTok})
	req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
	if st, ok := authenticateHostRequest(req, signer, room.Code); ok || st != http.StatusForbidden {
		t.Fatalf("expected 403 for bad host + valid player cookie, got st=%d ok=%v", st, ok)
	}

	// Wrong-room host token only -> 401.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+otherRoomHostTok)
	if st, ok := authenticateHostRequest(req, signer, room.Code); ok || st != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong-room host token, got st=%d ok=%v", st, ok)
	}

	// Whitespace-only Bearer falls through to valid host cookie.
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer   ")
	req.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: hostTok})
	if st, ok := authenticateHostRequest(req, signer, room.Code); !ok || st != http.StatusOK {
		t.Fatalf("expected 200 for whitespace bearer + host cookie, got st=%d ok=%v", st, ok)
	}

	// Join players with formula-injection names (including Unicode Cf and fullwidth equals).
	if _, _, err := room.JoinOrReclaimPlayer(context.Background(), "\u200b=SUM(1,2)", ""); err != nil {
		t.Fatalf("join player 1: %v", err)
	}
	if _, _, err := room.JoinOrReclaimPlayer(context.Background(), "\uff1d1+1", ""); err != nil {
		t.Fatalf("join player 2: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/rooms/{code}/export.csv", handleExportRoomCSV(hub, signer))

	// Missing room -> 404 (with valid host token for that code).
	reqMiss := httptest.NewRequest(http.MethodGet, "/api/rooms/ZZZZ99/export.csv", nil)
	reqMiss.Header.Set("Authorization", "Bearer "+signer.SignHost("ZZZZ99"))
	recMiss := httptest.NewRecorder()
	mux.ServeHTTP(recMiss, reqMiss)
	if recMiss.Code != http.StatusNotFound {
		t.Fatalf("missing room export status = %d, want 404", recMiss.Code)
	}

	// Unauthorized -> 401.
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	recNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("no-auth export status = %d, want 401", recNoAuth.Code)
	}

	// Player-only -> 403.
	reqPlayer := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	reqPlayer.Header.Set("Authorization", "Bearer "+playerTok)
	recPlayer := httptest.NewRecorder()
	mux.ServeHTTP(recPlayer, reqPlayer)
	if recPlayer.Code != http.StatusForbidden {
		t.Fatalf("player export status = %d, want 403", recPlayer.Code)
	}

	// Valid host export sanitizes formula cells and sets Cache-Control: no-store.
	reqOK := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	reqOK.Header.Set("Authorization", "Bearer "+hostTok)
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("host export status = %d, want 200", recOK.Code)
	}
	if recOK.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", recOK.Header().Get("Cache-Control"))
	}
	if !strings.Contains(recOK.Header().Get("Content-Disposition"), "sheetquiz-"+sanitizeFilenameCode(room.Code)+"-results.csv") {
		t.Fatalf("unexpected Content-Disposition: %q", recOK.Header().Get("Content-Disposition"))
	}
	records, err := csv.NewReader(recOK.Body).ReadAll()
	if err != nil || len(records) != 3 {
		t.Fatalf("unexpected CSV records: %#v err=%v", records, err)
	}
	for _, row := range records[1:] {
		if !strings.HasPrefix(row[1], "'") {
			t.Fatalf("expected formula-injection cell prefixed with apostrophe, got %q", row[1])
		}
	}

	// Stop room directly so hub still holds pointer momentarily or check Standings ErrRoomClosed -> 410.
	room.Stop()
	reqClosed := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	reqClosed.Header.Set("Authorization", "Bearer "+hostTok)
	recClosed := httptest.NewRecorder()
	mux.ServeHTTP(recClosed, reqClosed)
	if recClosed.Code != http.StatusGone && recClosed.Code != http.StatusNotFound {
		t.Fatalf("closed room export status = %d, want 410 or 404", recClosed.Code)
	}
}

func TestServerHardenR280RateLimiterEvictionAndWSHandlerGuards(t *testing.T) {
	lim := newIPRateLimiterWithCap(0, 0, 0)
	if lim.burst != 1 || lim.maxBuckets != defaultMaxRateLimitBuckets {
		t.Fatalf("unexpected defaults: burst=%v maxBuckets=%d", lim.burst, lim.maxBuckets)
	}

	baseTime := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := baseTime
	capped := newIPRateLimiterWithCap(2, time.Minute, 3)
	capped.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	if !capped.Allow("198.51.100.1") || !capped.Allow("198.51.100.2") || !capped.Allow("198.51.100.3") {
		t.Fatal("expected initial 3 buckets allowed")
	}
	// Trigger hard cap eviction of least-recently-seen entry (.1).
	if !capped.Allow("198.51.100.4") {
		t.Fatal("expected 4th bucket allowed via eviction")
	}
	if len(capped.buckets) != 3 {
		t.Fatalf("bucket count = %d, want 3", len(capped.buckets))
	}
	// Advance past staleTTL so tail eviction removes stale entries.
	mu.Lock()
	now = now.Add(defaultRateLimitStaleTTL + time.Second)
	mu.Unlock()
	if !capped.Allow("198.51.100.5") {
		t.Fatal("expected fresh bucket allowed after stale TTL")
	}
	// Backward clock skew must not panic or underflow tokens.
	mu.Lock()
	now = now.Add(-5 * time.Minute)
	mu.Unlock()
	_ = capped.Allow("198.51.100.5")

	// WS handler guards and live offline WS upgrade + invalid frames + clean close on room.Close.
	signer, err := auth.NewSigner("r280-ws-secret-0123456789abcdef")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	limit := int32(1)
	tracker := &wsConnTracker{limit: &limit}
	wsHandler := handleWS(hub, signer, []string{"allowed.example.invalid"}, tracker)

	// Disallowed origin -> 403.
	rOrigin := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&token="+hostTok, nil)
	rOrigin.Host = "quiz.example.invalid"
	rOrigin.Header.Set("Origin", "https://evil.example.invalid")
	rec := httptest.NewRecorder()
	wsHandler.ServeHTTP(rec, rOrigin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin status = %d, want 403", rec.Code)
	}

	// Missing room -> 404.
	rRoom := httptest.NewRequest(http.MethodGet, "/ws?room=NOPE99&token="+hostTok, nil)
	rec = httptest.NewRecorder()
	wsHandler.ServeHTTP(rec, rRoom)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing room status = %d, want 404", rec.Code)
	}

	// Role hint mismatch (host token with role=player) and unknown role hint -> 401.
	for _, role := range []string{"player", "spectator"} {
		rRole := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&role="+role+"&token="+hostTok, nil)
		rec = httptest.NewRecorder()
		wsHandler.ServeHTTP(rec, rRole)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("role=%q mismatch status = %d, want 401", role, rec.Code)
		}
	}

	// Busy tracker -> 503.
	if !tracker.acquire() {
		t.Fatal("expected tracker acquire")
	}
	rBusy := httptest.NewRequest(http.MethodGet, "/ws?room="+room.Code+"&role=host&token="+hostTok, nil)
	rec = httptest.NewRecorder()
	wsHandler.ServeHTTP(rec, rBusy)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("busy tracker status = %d, want 503", rec.Code)
	}
	tracker.release()

	// Real offline WS connection via httptest.Server.
	srv := httptest.NewServer(wsHandler)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + room.Code + "&role=host&token=" + url.QueryEscape(hostTok)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	defer conn.CloseNow()

	// Send binary frame, malformed JSON, and PLAYER_ANSWER missing question_index.
	if err := conn.Write(ctx, websocket.MessageBinary, []byte{0x01, 0x02}); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("{bad-json")); err != nil {
		t.Fatalf("write malformed: %v", err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"PLAYER_ANSWER","choice":0}`)); err != nil {
		t.Fatalf("write invalid answer: %v", err)
	}

	// Stopping room sends StatusGoingAway ("room closed") and releases the tracker slot.
	room.Stop()
	readErrCh := make(chan error, 1)
	go func() {
		for {
			_, _, err := conn.Read(ctx)
			if err != nil {
				readErrCh <- err
				return
			}
		}
	}()
	select {
	case rerr := <-readErrCh:
		if rerr == nil {
			t.Fatal("expected close error after room.Stop")
		}
		if st := websocket.CloseStatus(rerr); st != websocket.StatusGoingAway {
			t.Fatalf("expected StatusGoingAway on room stop, got %v (err=%v)", st, rerr)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for close frame after room.Stop")
	}
	deadline := time.Now().Add(3 * time.Second)
	for tracker.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("tracker active = %d after room close, want 0", got)
	}
}

func TestServerHardenR280ConcurrentCreateExportProxyAndWSRace(t *testing.T) {
	signer, err := auth.NewSigner("r280-concurrent-secret-0123456789")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	target, _ := url.Parse(upstream.URL)
	proxyHandler := newHostProxyHandlerWithTransport(target, nil, []byte("r280-proxy-race-key-0123456789"), nil)
	createHandler := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.invalid")
	exportMux := http.NewServeMux()
	exportMux.HandleFunc("GET /api/rooms/{code}/export.csv", handleExportRoomCSV(hub, signer))
	lim := newIPRateLimiterWithCap(50, time.Minute, 16)
	limit := int32(4)
	tracker := &wsConnTracker{limit: &limit}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				_ = rewriteAssetURLs(`<script src="./app.js"></script>`, map[string]string{"app.js": "h123"})
				_ = lim.Allow("198.51.100." + string(rune('1'+((id+i)%9))))

				if tracker.acquire() {
					tracker.release()
				}

				reqAuth := httptest.NewRequest(http.MethodGet, "/", nil)
				reqAuth.Header.Set("Authorization", "Bearer "+hostTok)
				if st, ok := authenticateHostRequest(reqAuth, signer, room.Code); !ok || st != http.StatusOK {
					t.Errorf("authenticateHostRequest failed: st=%d ok=%v", st, ok)
				}

				reqExp := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
				reqExp.Header.Set("Authorization", "Bearer "+hostTok)
				recExp := httptest.NewRecorder()
				exportMux.ServeHTTP(recExp, reqExp)
				if recExp.Code != http.StatusOK {
					t.Errorf("export status = %d", recExp.Code)
				}

				reqP := httptest.NewRequest(http.MethodGet, "http://public.example.invalid/host", nil)
				reqP.Header.Set("X-SheetQuiz-Test", "drop")
				recP := httptest.NewRecorder()
				proxyHandler.ServeHTTP(recP, reqP)
				if recP.Code != http.StatusOK {
					t.Errorf("proxy status = %d", recP.Code)
				}

				if id%2 == 0 && i == 0 {
					reqC := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true,"lang":"en"}`))
					reqC.Header.Set("Content-Type", "application/json")
					recC := httptest.NewRecorder()
					createHandler.ServeHTTP(recC, reqC)
					if recC.Code != http.StatusCreated && recC.Code != http.StatusServiceUnavailable {
						t.Errorf("create demo status = %d", recC.Code)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
