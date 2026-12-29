package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestHTTPServerTimeoutsAndMaxHeaderBytes(t *testing.T) {
	srv := newHTTPServer(":8080", http.NewServeMux())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Fatalf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 64<<10 {
		t.Fatalf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 64<<10)
	}
}

func TestWarnIfEmptySessionSecret(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	})

	warnIfEmptySessionSecret("non-empty-secret")
	if buf.Len() != 0 {
		t.Fatalf("unexpected warning for non-empty secret: %q", buf.String())
	}

	warnIfEmptySessionSecret("   ")
	if !strings.Contains(buf.String(), "WARN: SESSION_SECRET is empty") {
		t.Fatalf("expected empty SESSION_SECRET warning, got %q", buf.String())
	}
}

func TestProxyDeduplicatesCSPAndSecurityHeaders(t *testing.T) {
	signer, err := auth.NewSigner("proxy-dedupe-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "https://host.quiz.example.com", "")

	// Upstream app server emits security headers + GA/Picker CSP.
	upstreamMux := http.NewServeMux()
	upstreamMux.HandleFunc("GET /healthz", handleHealth)
	upstreamHandler := buildAppHandler(
		upstreamMux,
		hub,
		signer,
		iap,
		nil,
		nil,
		"https://quiz.example.com",
		"https://host.quiz.example.com",
		origins,
		"G-EXAMPLETAG1",
		"example.com",
		pickerConfig{ClientID: "cid", APIKey: "key", AppID: "app"},
	)
	upstreamSrv := httptest.NewServer(upstreamHandler)
	defer upstreamSrv.Close()

	targetURL, _ := url.Parse(upstreamSrv.URL)
	proxyMux := http.NewServeMux()
	proxyMux.HandleFunc("GET /healthz", handleHealth)
	// Proxy runs with its own securityHeadersMiddleware (without GA/Picker enabled).
	proxyHandler := buildHostProxyHandler(proxyMux, targetURL, iap, signer.KeyMaterial(), buildContentSecurityPolicy(false, false))
	proxySrv := httptest.NewServer(proxyHandler)
	defer proxySrv.Close()

	// 1. Proxied response must have exactly ONE of each security header and preserve upstream CSP.
	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/host", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /host through proxy: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /host status = %d, want 200", resp.StatusCode)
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
		vals := resp.Header.Values(hdr)
		if len(vals) != 1 {
			t.Fatalf("header %s appeared %d times (%v), want exactly 1", hdr, len(vals), vals)
		}
	}
	if hsts := resp.Header.Get("Strict-Transport-Security"); hsts != "max-age=31536000; includeSubDomains; preload" {
		t.Fatalf("proxied HSTS = %q, want max-age=31536000; includeSubDomains; preload", hsts)
	}
	if coop := resp.Header.Get("Cross-Origin-Opener-Policy"); coop != "same-origin-allow-popups" {
		t.Fatalf("proxied COOP = %q, want same-origin-allow-popups", coop)
	}
	if corp := resp.Header.Get("Cross-Origin-Resource-Policy"); corp != "same-origin" {
		t.Fatalf("proxied CORP = %q, want same-origin", corp)
	}
	if pp := resp.Header.Get("Permissions-Policy"); pp != "camera=(), microphone=(), geolocation=(), payment=(), usb=(), browsing-topics=()" {
		t.Fatalf("proxied Permissions-Policy = %q", pp)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "https://www.googletagmanager.com") || !strings.Contains(csp, "https://apis.google.com") || !strings.Contains(csp, "upgrade-insecure-requests") {
		t.Fatalf("proxied CSP lost expected directives: %q", csp)
	}

	// 2. Direct proxy /healthz response still receives all security headers once.
	hReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/healthz", nil)
	hReq.Header.Set("X-Forwarded-Proto", "https")
	hResp, err := http.DefaultClient.Do(hReq)
	if err != nil {
		t.Fatalf("GET /healthz on proxy: %v", err)
	}
	_ = hResp.Body.Close()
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
		if vals := hResp.Header.Values(hdr); len(vals) != 1 {
			t.Fatalf("/healthz header %s appeared %d times (%v), want 1", hdr, len(vals), vals)
		}
	}

	// 3. Proxy /.well-known/security.txt returns RFC 9116 text/plain directly.
	secReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/.well-known/security.txt", nil)
	secReq.Header.Set("X-Forwarded-Proto", "https")
	secResp, err := http.DefaultClient.Do(secReq)
	if err != nil {
		t.Fatalf("GET /.well-known/security.txt on proxy: %v", err)
	}
	secBody, _ := io.ReadAll(secResp.Body)
	_ = secResp.Body.Close()
	if secResp.StatusCode != http.StatusOK || !strings.HasPrefix(secResp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("proxy security.txt status=%d ct=%q", secResp.StatusCode, secResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(secBody), "Canonical: https://quiz.netdev.be/.well-known/security.txt") {
		t.Fatalf("unexpected proxy security.txt body: %q", string(secBody))
	}
}

func TestRoomCapacityStatusCodes503And409(t *testing.T) {
	signer, err := auth.NewSigner("capacity-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHubWithMaxRooms(10*time.Minute, time.Minute, 1)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	// 1. First room succeeds (201), second room hits ErrTooManyRooms -> 503.
	resp1, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true}`))
	if err != nil {
		t.Fatalf("POST room 1: %v", err)
	}
	var room1 struct {
		RoomCode string `json:"room_code"`
	}
	_ = json.NewDecoder(resp1.Body).Decode(&room1)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusCreated || room1.RoomCode == "" {
		t.Fatalf("room 1 status=%d code=%q, want 201", resp1.StatusCode, room1.RoomCode)
	}

	resp2, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true}`))
	if err != nil {
		t.Fatalf("POST room 2: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("room 2 status = %d, want 503 Service Unavailable", resp2.StatusCode)
	}

	// 2. Cap room to 1 player: first join -> 201, second join hits ErrRoomFull -> 409.
	room, ok := hub.GetRoom(room1.RoomCode)
	if !ok {
		t.Fatalf("room %s not found in hub", room1.RoomCode)
	}
	room.SetMaxPlayers(1)

	j1, err := http.Post(srv.URL+"/api/rooms/"+room1.RoomCode+"/join", "application/json", strings.NewReader(`{"name":"Alice"}`))
	if err != nil {
		t.Fatalf("join 1: %v", err)
	}
	_ = j1.Body.Close()
	if j1.StatusCode != http.StatusCreated {
		t.Fatalf("join 1 status = %d, want 201", j1.StatusCode)
	}

	j2, err := http.Post(srv.URL+"/api/rooms/"+room1.RoomCode+"/join", "application/json", strings.NewReader(`{"name":"Bob"}`))
	if err != nil {
		t.Fatalf("join 2: %v", err)
	}
	_ = j2.Body.Close()
	if j2.StatusCode != http.StatusConflict {
		t.Fatalf("join 2 (ErrRoomFull) status = %d, want 409 Conflict", j2.StatusCode)
	}
}

func TestIPRateLimiterCapEvictionAndRoutes(t *testing.T) {
	// 1. Unit-test hard cap and LRU/stale eviction.
	now := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	lim := newIPRateLimiterWithCap(2, time.Minute, 5)
	lim.nowFn = func() time.Time { return now }

	for i := 0; i < 25; i++ {
		ip := fmt.Sprintf("203.0.113.%d", i+1)
		if !lim.Allow(ip) {
			t.Fatalf("first request for %s should be allowed", ip)
		}
		if len(lim.buckets) > 5 || lim.lru.Len() > 5 {
			t.Fatalf("limiter exceeded cap: map=%d lru=%d max=5", len(lim.buckets), lim.lru.Len())
		}
	}
	// Most recent 5 IPs (21..25) are tracked; IP 25 should hit burst limit on 3rd call.
	if !lim.Allow("203.0.113.25") {
		t.Fatal("2nd request for hot IP should be allowed")
	}
	if lim.Allow("203.0.113.25") {
		t.Fatal("3rd request for hot IP should be rejected")
	}

	// Advance past staleTTL so all previous entries are pruned cleanly on next insert.
	now = now.Add(15 * time.Minute)
	if !lim.Allow("198.51.100.1") {
		t.Fatal("new IP after staleTTL should be allowed")
	}
	if len(lim.buckets) != 1 || lim.lru.Len() != 1 {
		t.Fatalf("expected stale buckets evicted, got map=%d lru=%d", len(lim.buckets), lim.lru.Len())
	}

	// 2. Verify /api/rooms/{code}, /qr, and /api/oauth/google/* are rate-limited.
	signer, err := auth.NewSigner("ratelimit-routes-secret")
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
	googleOAuth, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{
		ClientID:      "test-client-id",
		ClientSecret:  "test-client-secret",
		PublicBaseURL: "https://quiz.example.com",
		CookieKey:     signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, googleOAuth, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	assertRateLimited := func(name, path, ip string, attempts int) {
		t.Helper()
		got429 := false
		for i := 0; i < attempts; i++ {
			req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
			req.Header.Set("X-Forwarded-For", ip)
			resp, err := noRedirectClient.Do(req)
			if err != nil {
				t.Fatalf("%s req %d: %v", name, i, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusTooManyRequests {
				got429 = true
				break
			}
		}
		if !got429 {
			t.Fatalf("expected 429 Too Many Requests on %s within %d requests", name, attempts)
		}
	}

	assertRateLimited("GET /api/rooms/{code}", "/api/rooms/"+room.Code, "203.0.113.10", 300)
	assertRateLimited("GET /api/rooms/{code}/qr", "/api/rooms/"+room.Code+"/qr", "203.0.113.11", 100)
	assertRateLimited("GET /api/oauth/google/start", "/api/oauth/google/start", "203.0.113.12", 30)
}

func TestCSVUploadAndHostOnlyExportCSV(t *testing.T) {
	signer, err := auth.NewSigner("csv-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	sampleQCSV := "type,question,option_a,option_b,correct_option,time_sec\nmcq,2+2?,3,4,B,15\n"
	sampleMetaCSV := "title,default_time_sec,scoring_mode\nLocal CSV Trivia,20,standard\n"

	// 1. Create room via JSON questions_csv + meta_csv.
	jsonPayload, _ := json.Marshal(map[string]any{
		"questions_csv": sampleQCSV,
		"meta_csv":      sampleMetaCSV,
	})
	resp, err := http.Post(srv.URL+"/api/rooms", "application/json", bytes.NewReader(jsonPayload))
	if err != nil {
		t.Fatalf("POST JSON CSV: %v", err)
	}
	var created struct {
		RoomCode      string `json:"room_code"`
		HostToken     string `json:"host_token"`
		Title         string `json:"title"`
		QuestionCount int    `json:"question_count"`
		ScoringMode   string `json:"scoring_mode"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || created.Title != "Local CSV Trivia" || created.QuestionCount != 1 || created.ScoringMode != "standard" {
		t.Fatalf("unexpected JSON CSV create response: status=%d body=%+v", resp.StatusCode, created)
	}

	// 2. Create room via multipart/form-data upload.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("questions", "quiz.csv")
	_, _ = fw.Write([]byte(sampleQCSV))
	_ = mw.WriteField("title", "Multipart Quiz")
	_ = mw.WriteField("scoring_mode", "speed")
	_ = mw.Close()

	mpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", &mpBuf)
	mpReq.Header.Set("Content-Type", mw.FormDataContentType())
	mpResp, err := http.DefaultClient.Do(mpReq)
	if err != nil {
		t.Fatalf("POST multipart CSV: %v", err)
	}
	var mpCreated struct {
		RoomCode      string `json:"room_code"`
		Title         string `json:"title"`
		QuestionCount int    `json:"question_count"`
	}
	_ = json.NewDecoder(mpResp.Body).Decode(&mpCreated)
	_ = mpResp.Body.Close()
	if mpResp.StatusCode != http.StatusCreated || mpCreated.Title != "Multipart Quiz" || mpCreated.QuestionCount != 1 {
		t.Fatalf("unexpected multipart CSV create response: status=%d body=%+v", mpResp.StatusCode, mpCreated)
	}

	// 3. Invalid CSV returns 422.
	badPayload, _ := json.Marshal(map[string]any{"questions_csv": "not_a_valid_header\nfoo\n"})
	badResp, err := http.Post(srv.URL+"/api/rooms", "application/json", bytes.NewReader(badPayload))
	if err != nil {
		t.Fatalf("POST invalid CSV: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid CSV status = %d, want 422", badResp.StatusCode)
	}

	// 4. Join players (including one with a CSV formula-injection nickname).
	joinPlayer := func(name string) string {
		body, _ := json.Marshal(map[string]string{"name": name})
		jResp, err := http.Post(srv.URL+"/api/rooms/"+created.RoomCode+"/join", "application/json", bytes.NewReader(body))
		if err != nil || jResp.StatusCode != http.StatusCreated {
			t.Fatalf("join %q failed: err=%v resp=%v", name, err, jResp)
		}
		var out struct {
			PlayerToken string `json:"player_token"`
		}
		_ = json.NewDecoder(jResp.Body).Decode(&out)
		_ = jResp.Body.Close()
		return out.PlayerToken
	}
	playerTok := joinPlayer("=CMD('calc')")
	_ = joinPlayer("Alice")

	// 5. Export CSV auth enforcement: unauthenticated -> 401, player -> 403, wrong room host -> 401.
	exportURL := srv.URL + "/api/rooms/" + created.RoomCode + "/export.csv"
	unauthResp, err := http.Get(exportURL)
	if err != nil {
		t.Fatalf("unauth export: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth export status = %d, want 401", unauthResp.StatusCode)
	}

	playerReq, _ := http.NewRequest(http.MethodGet, exportURL, nil)
	playerReq.Header.Set("Authorization", "Bearer "+playerTok)
	playerResp, err := http.DefaultClient.Do(playerReq)
	if err != nil {
		t.Fatalf("player export: %v", err)
	}
	_ = playerResp.Body.Close()
	if playerResp.StatusCode != http.StatusForbidden {
		t.Fatalf("player export status = %d, want 403", playerResp.StatusCode)
	}

	wrongRoomReq, _ := http.NewRequest(http.MethodGet, exportURL, nil)
	wrongRoomReq.Header.Set("Authorization", "Bearer "+signer.SignHost(mpCreated.RoomCode))
	wrongRoomResp, err := http.DefaultClient.Do(wrongRoomReq)
	if err != nil {
		t.Fatalf("wrong room export: %v", err)
	}
	_ = wrongRoomResp.Body.Close()
	if wrongRoomResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong room host export status = %d, want 401", wrongRoomResp.StatusCode)
	}

	// 6. Valid host export succeeds with sanitized CSV cells and attachment headers.
	hostReq, _ := http.NewRequest(http.MethodGet, exportURL, nil)
	hostReq.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: created.HostToken})
	hostResp, err := http.DefaultClient.Do(hostReq)
	if err != nil {
		t.Fatalf("host export: %v", err)
	}
	csvRaw, _ := io.ReadAll(hostResp.Body)
	_ = hostResp.Body.Close()
	if hostResp.StatusCode != http.StatusOK {
		t.Fatalf("host export status = %d, want 200 (body=%q)", hostResp.StatusCode, string(csvRaw))
	}
	if ct := hostResp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/csv") {
		t.Fatalf("Content-Type = %q, want text/csv", ct)
	}
	if cd := hostResp.Header.Get("Content-Disposition"); !strings.Contains(cd, "sheetquiz-"+created.RoomCode+"-results.csv") {
		t.Fatalf("unexpected Content-Disposition: %q", cd)
	}
	if cc := hostResp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("export Cache-Control = %q, want no-store", cc)
	}

	rows, err := csv.NewReader(bytes.NewReader(csvRaw)).ReadAll()
	if err != nil {
		t.Fatalf("parse exported CSV: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected header + 2 player rows, got %d rows: %v", len(rows), rows)
	}
	if strings.Join(rows[0], ",") != "rank,name,score,streak,connected" {
		t.Fatalf("unexpected CSV header: %v", rows[0])
	}
	foundSanitized := false
	for _, row := range rows[1:] {
		if row[1] == "'=CMD('calc')" {
			foundSanitized = true
		}
		if strings.HasPrefix(row[1], "=") {
			t.Fatalf("CSV formula injection not neutralized: %q", row[1])
		}
	}
	if !foundSanitized {
		t.Fatalf("expected sanitized formula player row in %v", rows)
	}
}

func TestSubpathSafeHostRedirectAndAssetCacheBusting(t *testing.T) {
	signer, err := auth.NewSigner("redirect-cache-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", nil, "", ""))
	defer srv.Close()

	noRedirect := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	// 1. /host/ redirects relatively so reverse-proxy subpaths (/quiz/host/ -> /quiz/host) are preserved.
	r1, err := noRedirect.Get(srv.URL + "/host/?lang=fr")
	if err != nil {
		t.Fatalf("GET /host/: %v", err)
	}
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("/host/ status = %d, want 301", r1.StatusCode)
	}
	loc := r1.Header.Get("Location")
	if loc != "../host?lang=fr" {
		t.Fatalf("/host/ Location = %q, want %q", loc, "../host?lang=fr")
	}
	subBase, _ := url.Parse("https://example.com/quiz/host/?lang=fr")
	resolved, err := subBase.Parse(loc)
	if err != nil || resolved.String() != "https://example.com/quiz/host?lang=fr" {
		t.Fatalf("subpath resolution = %q (err=%v), want https://example.com/quiz/host?lang=fr", resolved, err)
	}

	// 2. HTML rewrites embedded asset URLs with ?v=<hash> and matching requests get immutable caching.
	rootResp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	bodyBytes, _ := io.ReadAll(rootResp.Body)
	_ = rootResp.Body.Close()
	body := string(bodyBytes)

	stylesHash := assetHashes["styles.css"]
	coreHash := assetHashes["core.js"]
	if stylesHash == "" || coreHash == "" {
		t.Fatalf("missing computed asset hashes: styles=%q core=%q", stylesHash, coreHash)
	}
	if !strings.Contains(body, `href="./styles.css?v=`+stylesHash+`"`) {
		t.Fatalf("index.html missing versioned styles.css link")
	}
	if !strings.Contains(body, `src="./core.js?v=`+coreHash+`"`) {
		t.Fatalf("index.html missing versioned core.js script")
	}
	if !strings.Contains(body, `href="./"`) {
		t.Fatalf("index.html brand home link href=\"./\" should remain unmodified")
	}

	immResp, err := http.Get(srv.URL + "/styles.css?v=" + stylesHash)
	if err != nil {
		t.Fatalf("GET versioned styles.css: %v", err)
	}
	_ = immResp.Body.Close()
	if got := immResp.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("versioned styles.css Cache-Control = %q, want immutable", got)
	}

	staleResp, err := http.Get(srv.URL + "/styles.css?v=wronghash")
	if err != nil {
		t.Fatalf("GET stale-hash styles.css: %v", err)
	}
	_ = staleResp.Body.Close()
	if got := staleResp.Header.Get("Cache-Control"); got != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf("mismatched-hash styles.css Cache-Control = %q, want short cache", got)
	}
}

func TestWSTTLExpiryNonDeadlockReadLimitAndKeepalive(t *testing.T) {
	origInterval, origTimeout := wsPingInterval, wsPingTimeout
	wsPingInterval = 40 * time.Millisecond
	wsPingTimeout = 2 * time.Second
	t.Cleanup(func() {
		wsPingInterval = origInterval
		wsPingTimeout = origTimeout
	})

	signer, err := auth.NewSigner("ws-lifecycle-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(120*time.Millisecond, 30*time.Millisecond)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "", "", nil, "", ""))
	// Close server explicitly at end of test with timeout guard to prove zero hung handlers.

	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	p1, err := room.JoinPlayer(context.Background(), "Alice")
	if err != nil {
		t.Fatalf("JoinPlayer: %v", err)
	}
	p2, err := room.JoinPlayer(context.Background(), "Bob")
	if err != nil {
		t.Fatalf("JoinPlayer p2: %v", err)
	}

	wsBase := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + url.QueryEscape(room.Code)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Connect host and player p1; verify initial STATE_SYNC and ping keepalive while reading.
	hostConn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(signer.SignHost(room.Code)), nil)
	if err != nil {
		t.Fatalf("dial host WS: %v", err)
	}
	defer hostConn.Close(websocket.StatusNormalClosure, "")

	p1Conn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, p1.ID)), nil)
	if err != nil {
		t.Fatalf("dial p1 WS: %v", err)
	}
	defer p1Conn.Close(websocket.StatusNormalClosure, "")

	readUntilStateSync := func(name string, c *websocket.Conn) {
		t.Helper()
		for range 5 {
			_, raw, err := c.Read(ctx)
			if err != nil {
				t.Fatalf("%s initial read: err=%v", name, err)
			}
			if strings.Contains(string(raw), `"STATE_SYNC"`) {
				return
			}
		}
		t.Fatalf("%s did not receive STATE_SYNC", name)
	}
	readUntilStateSync("host", hostConn)
	readUntilStateSync("p1", p1Conn)

	// 2. Normal client disconnect on p2 must NOT deadlock handleWS on writeDone.
	p2Conn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, p2.ID)), nil)
	if err != nil {
		t.Fatalf("dial p2 WS: %v", err)
	}
	if _, _, err := p2Conn.Read(ctx); err != nil {
		t.Fatalf("p2 initial read: %v", err)
	}
	_ = p2Conn.Close(websocket.StatusNormalClosure, "bye")

	// 3. Oversized inbound WS frame (> 4096 bytes) is rejected by conn.SetReadLimit(4096).
	p3, err := room.JoinPlayer(context.Background(), "Oversize")
	if err != nil {
		t.Fatalf("JoinPlayer p3: %v", err)
	}
	p3Conn, _, err := websocket.Dial(ctx, wsBase+"&token="+url.QueryEscape(signer.SignPlayer(room.Code, p3.ID)), nil)
	if err != nil {
		t.Fatalf("dial p3 WS: %v", err)
	}
	defer p3Conn.Close(websocket.StatusNormalClosure, "")
	if _, _, err := p3Conn.Read(ctx); err != nil {
		t.Fatalf("p3 initial read: %v", err)
	}
	oversized := `{"type":"PLAYER_ANSWER","text":"` + strings.Repeat("a", 5000) + `"}`
	_ = p3Conn.Write(ctx, websocket.MessageText, []byte(oversized))
	readErrCh := make(chan error, 1)
	go func() {
		for {
			_, _, rerr := p3Conn.Read(ctx)
			if rerr != nil {
				readErrCh <- rerr
				return
			}
		}
	}()
	select {
	case rerr := <-readErrCh:
		if rerr == nil {
			t.Fatal("expected error closing oversized WS client")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for oversized WS client to be closed")
	}

	// 4. Wait for room TTL expiry (keeping clients reading so pings are answered until expiry).
	waitClosed := func(name string, c *websocket.Conn) chan error {
		ch := make(chan error, 1)
		go func() {
			for {
				_, _, rerr := c.Read(ctx)
				if rerr != nil {
					ch <- rerr
					return
				}
			}
		}()
		return ch
	}
	hostClosed := waitClosed("host", hostConn)
	p1Closed := waitClosed("p1", p1Conn)

	// Room TTL is 120ms and GC runs every 30ms; both connections must close cleanly without deadlock.
	select {
	case <-hostClosed:
	case <-time.After(2 * time.Second):
		t.Fatal("host WS did not close after room TTL expiry")
	}
	select {
	case <-p1Closed:
	case <-time.After(2 * time.Second):
		t.Fatal("player WS did not close after room TTL expiry")
	}

	// 5. srv.Close() waits for all active HTTP/WS handler goroutines to exit — must not hang.
	srvDone := make(chan struct{})
	go func() {
		srv.Close()
		close(srvDone)
	}()
	select {
	case <-srvDone:
	case <-time.After(3 * time.Second):
		t.Fatal("httptest.Server.Close() hung — leaked or deadlocked handleWS goroutine")
	}
}

func TestAPIHealthzWSOriginBeforeRoomCSPAndClientIPHardening(t *testing.T) {
	signer, err := auth.NewSigner("hardening-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.HandleFunc("GET /api/healthz", handleHealth)
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	// 1. GET /api/healthz returns 200 JSON {"status":"ok"} and skips gzip for tiny body.
	rawClient := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	hReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/healthz", nil)
	hReq.Header.Set("Accept-Encoding", "gzip")
	hResp, err := rawClient.Do(hReq)
	if err != nil {
		t.Fatalf("GET /api/healthz: %v", err)
	}
	hBody, _ := io.ReadAll(hResp.Body)
	_ = hResp.Body.Close()
	if hResp.StatusCode != http.StatusOK || !strings.Contains(string(hBody), `"status":"ok"`) {
		t.Fatalf("GET /api/healthz status=%d body=%q", hResp.StatusCode, string(hBody))
	}
	if hResp.Header.Get("Content-Encoding") == "gzip" {
		t.Fatal("GET /api/healthz tiny response should not be gzipped")
	}

	// 2. CSP omits ws: on HTTPS, splits style-src-elem (zero 'unsafe-inline') + style-src-attr 'unsafe-inline', and includes form-action 'self' and upgrade-insecure-requests.
	csp := hResp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("CSP missing form-action 'self': %q", csp)
	}
	if !strings.Contains(csp, "upgrade-insecure-requests") {
		t.Fatalf("CSP missing upgrade-insecure-requests: %q", csp)
	}
	if strings.Contains(csp, " ws:") {
		t.Fatalf("HTTPS CSP should not allow insecure ws:: %q", csp)
	}
	if !strings.Contains(csp, "style-src-elem 'self' https://fonts.googleapis.com;") {
		t.Fatalf("CSP missing hardened style-src-elem: %q", csp)
	}
	if !strings.Contains(csp, "style-src-attr 'unsafe-inline';") {
		t.Fatalf("CSP missing style-src-attr 'unsafe-inline': %q", csp)
	}
	if strings.Contains(csp, "style-src ") {
		t.Fatalf("CSP should use Level 3 style-src-elem/style-src-attr instead of legacy style-src: %q", csp)
	}
	if localCSP := buildContentSecurityPolicy(false, false, true); !strings.Contains(localCSP, "connect-src 'self' wss: ws:") {
		t.Fatalf("local HTTP CSP missing ws:: %q", localCSP)
	}

	// 2b. GET /.well-known/security.txt returns RFC 9116 text/plain + hardened headers.
	secReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/.well-known/security.txt", nil)
	secReq.Header.Set("X-Forwarded-Proto", "https")
	secResp, err := http.DefaultClient.Do(secReq)
	if err != nil {
		t.Fatalf("GET /.well-known/security.txt: %v", err)
	}
	secBody, _ := io.ReadAll(secResp.Body)
	_ = secResp.Body.Close()
	if secResp.StatusCode != http.StatusOK || !strings.HasPrefix(secResp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("security.txt status=%d ct=%q", secResp.StatusCode, secResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(secBody), "Canonical: https://quiz.netdev.be/.well-known/security.txt") || !strings.Contains(string(secBody), "https://github.com/jpaquay/sheetquiz/security/advisories/new") {
		t.Fatalf("unexpected security.txt body: %q", string(secBody))
	}
	if got := secResp.Header.Get("Strict-Transport-Security"); got != "max-age=31536000; includeSubDomains; preload" {
		t.Fatalf("HSTS = %q, want max-age=31536000; includeSubDomains; preload", got)
	}
	if got := secResp.Header.Get("Cross-Origin-Opener-Policy"); got != "same-origin-allow-popups" {
		t.Fatalf("COOP = %q, want same-origin-allow-popups", got)
	}
	if got := secResp.Header.Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Fatalf("CORP = %q, want same-origin", got)
	}
	if got := secResp.Header.Get("Permissions-Policy"); got != "camera=(), microphone=(), geolocation=(), payment=(), usb=(), browsing-topics=()" {
		t.Fatalf("Permissions-Policy = %q", got)
	}

	// 3. /ws checks Origin BEFORE hub.GetRoom(code) -> 403 even on nonexistent room AUDIT0.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=AUDIT0"
	_, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": []string{"https://evil-origin.invalid"}},
	})
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted Origin on nonexistent room, err=%v resp=%v", err, wsResp)
	}

	// 4. POST /api/rooms/{code}/join blocks cross-origin CSRF.
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	joinReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Alice"}`))
	joinReq.Header.Set("Content-Type", "application/json")
	joinReq.Header.Set("Origin", "https://evil-origin.invalid")
	joinResp, err := http.DefaultClient.Do(joinReq)
	if err != nil {
		t.Fatalf("cross-origin join: %v", err)
	}
	_ = joinResp.Body.Close()
	if joinResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin join status = %d, want 403", joinResp.StatusCode)
	}

	// 5. sanitizeCSVCell neutralizes leading whitespace & newline formula injection.
	for _, raw := range []string{"=CMD()", " =CMD()", "\n=CMD()", "\t+1", "\r-1", " @SUM(1,2)"} {
		if got := sanitizeCSVCell(raw); !strings.HasPrefix(got, "'") {
			t.Fatalf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", raw, got)
		}
	}

	// 6. clientIP ignores XFF from untrusted public RemoteAddr and buckets IPv6 by /64.
	untrustedReq, _ := http.NewRequest(http.MethodGet, "/", nil)
	untrustedReq.RemoteAddr = "198.51.100.44:12345"
	untrustedReq.Header.Set("X-Forwarded-For", "203.0.113.99")
	if got := clientIP(untrustedReq); got != "198.51.100.44" {
		t.Fatalf("clientIP with public RemoteAddr = %q, want 198.51.100.44", got)
	}

	v6Req1, _ := http.NewRequest(http.MethodGet, "/", nil)
	v6Req1.RemoteAddr = "127.0.0.1:5000"
	v6Req1.Header.Set("X-Forwarded-For", "2606:4700:4700:1111::1")
	v6Req2, _ := http.NewRequest(http.MethodGet, "/", nil)
	v6Req2.RemoteAddr = "127.0.0.1:5001"
	v6Req2.Header.Set("X-Forwarded-For", "2606:4700:4700:1111:dead:beef::99")
	if ip1, ip2 := clientIP(v6Req1), clientIP(v6Req2); ip1 != ip2 || ip1 != "2606:4700:4700:1111::" {
		t.Fatalf("expected IPv6 /64 normalization: ip1=%q ip2=%q", ip1, ip2)
	}
}

func TestPlayerSessionCookieReclaimAndRoomConfig(t *testing.T) {
	signer, err := auth.NewSigner("session-reclaim-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	publicBaseURL := "https://quiz.example.com"

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, publicBaseURL, "", origins, "", ""))
	defer srv.Close()

	// 1. POST /api/rooms with demo=true, lang=fr, wait_for_read=true, practice_count=2
	createResp, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true,"lang":"fr","wait_for_read":true,"practice_count":2}`))
	if err != nil {
		t.Fatalf("POST /api/rooms: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(createResp.Body)
		t.Fatalf("POST /api/rooms status=%d body=%s", createResp.StatusCode, body)
	}
	var created struct {
		RoomCode string `json:"room_code"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	room, ok := hub.GetRoom(created.RoomCode)
	if !ok {
		t.Fatalf("room %q not found in hub", created.RoomCode)
	}
	hostConn := &game.ClientConn{IsHost: true, Conn: new(websocket.Conn), SendCh: make(chan []byte, 16)}
	room.Register(hostConn)
	defer room.Unregister(hostConn)
	rawSync := <-hostConn.SendCh
	var syncMsg game.StateSyncMsg
	if err := json.Unmarshal(rawSync, &syncMsg); err != nil {
		t.Fatalf("unmarshal host STATE_SYNC: %v", err)
	}
	if !syncMsg.WaitForRead || syncMsg.PracticeCount != 2 || syncMsg.QuizLang != "fr" {
		t.Fatalf("unexpected room STATE_SYNC config: %+v", syncMsg)
	}

	// 2. GET /api/rooms/{code}/session without cookie => active:false
	noCookieResp, err := http.Get(srv.URL + "/api/rooms/" + created.RoomCode + "/session")
	if err != nil {
		t.Fatalf("GET session no cookie: %v", err)
	}
	var noCookieBody struct {
		Active bool `json:"active"`
	}
	_ = json.NewDecoder(noCookieResp.Body).Decode(&noCookieBody)
	_ = noCookieResp.Body.Close()
	if noCookieBody.Active {
		t.Fatal("expected active=false without player cookie")
	}

	// 3. Join as Mamie => sets sq_player cookie; GET /session resumes same player ID;
	// after disconnect, POST /join with cookie reclaims Mamie (HTTP 200 reclaimed:true).
	joinResp, err := http.Post(srv.URL+"/api/rooms/"+created.RoomCode+"/join", "application/json", strings.NewReader(`{"name":"Mamie"}`))
	if err != nil {
		t.Fatalf("POST join: %v", err)
	}
	var joined struct {
		PlayerID  string `json:"player_id"`
		Name      string `json:"name"`
		Reclaimed bool   `json:"reclaimed"`
	}
	_ = json.NewDecoder(joinResp.Body).Decode(&joined)
	_ = joinResp.Body.Close()
	if joinResp.StatusCode != http.StatusCreated || joined.Reclaimed || joined.PlayerID == "" {
		t.Fatalf("unexpected initial join: status=%d body=%+v", joinResp.StatusCode, joined)
	}
	var playerCookie *http.Cookie
	for _, c := range joinResp.Cookies() {
		if c.Name == auth.PlayerCookieName {
			playerCookie = c
		}
	}
	if playerCookie == nil {
		t.Fatalf("expected %s cookie on join", auth.PlayerCookieName)
	}

	sessReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/rooms/"+created.RoomCode+"/session", nil)
	sessReq.AddCookie(playerCookie)
	sessResp, err := http.DefaultClient.Do(sessReq)
	if err != nil {
		t.Fatalf("GET /session with cookie: %v", err)
	}
	var sessBody struct {
		Active      bool   `json:"active"`
		PlayerID    string `json:"player_id"`
		PlayerToken string `json:"player_token"`
	}
	_ = json.NewDecoder(sessResp.Body).Decode(&sessBody)
	_ = sessResp.Body.Close()
	if !sessBody.Active || sessBody.PlayerID != joined.PlayerID || sessBody.PlayerToken == "" {
		t.Fatalf("unexpected /session response: %+v", sessBody)
	}

	rejoinReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+created.RoomCode+"/join", strings.NewReader(`{"name":""}`))
	rejoinReq.Header.Set("Content-Type", "application/json")
	rejoinReq.AddCookie(playerCookie)
	rejoinResp, err := http.DefaultClient.Do(rejoinReq)
	if err != nil {
		t.Fatalf("POST rejoin with cookie: %v", err)
	}
	var rejoined struct {
		PlayerID  string `json:"player_id"`
		Name      string `json:"name"`
		Reclaimed bool   `json:"reclaimed"`
	}
	_ = json.NewDecoder(rejoinResp.Body).Decode(&rejoined)
	_ = rejoinResp.Body.Close()
	if rejoinResp.StatusCode != http.StatusOK || !rejoined.Reclaimed || rejoined.PlayerID != joined.PlayerID || rejoined.Name != "Mamie" {
		t.Fatalf("expected 200 reclaimed=true for cookie rejoin: status=%d body=%+v", rejoinResp.StatusCode, rejoined)
	}
}

func TestSecurityA11yPerfHardening(t *testing.T) {
	signer, err := auth.NewSigner("hardening-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	publicBaseURL := "https://quiz.example.com"

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, publicBaseURL, "", origins, "", ""))
	defer srv.Close()

	// 1. /robots.txt returns 200 text/plain disallowing /api/ and /ws.
	robResp, err := http.Get(srv.URL + "/robots.txt")
	if err != nil {
		t.Fatalf("GET /robots.txt: %v", err)
	}
	robBody, _ := io.ReadAll(robResp.Body)
	_ = robResp.Body.Close()
	if robResp.StatusCode != http.StatusOK || !strings.HasPrefix(robResp.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("robots.txt status=%d ct=%q", robResp.StatusCode, robResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(robBody), "Disallow: /api/") || !strings.Contains(string(robBody), "Disallow: /ws") {
		t.Fatalf("unexpected robots.txt body: %q", string(robBody))
	}

	// 2. Pre-compressed static assets (/core.js, /styles.css, /) include ETag, Content-Encoding: gzip, Content-Length, and 304 on If-None-Match.
	noDecompClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}
	for _, p := range []string{"/", "/core.js", "/styles.css"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+p, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		resp, err := noDecompClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", p, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", p, resp.StatusCode)
		}
		if ce := resp.Header.Get("Content-Encoding"); ce != "gzip" {
			t.Fatalf("GET %s Content-Encoding=%q, want gzip", p, ce)
		}
		if resp.Header.Get("Content-Length") == "" {
			t.Fatalf("GET %s missing Content-Length on pre-compressed asset", p)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s missing ETag", p)
		}
		condReq, _ := http.NewRequest(http.MethodGet, srv.URL+p, nil)
		condReq.Header.Set("Accept-Encoding", "gzip")
		condReq.Header.Set("If-None-Match", etag)
		condResp, err := noDecompClient.Do(condReq)
		if err != nil {
			t.Fatalf("conditional GET %s: %v", p, err)
		}
		condBody, _ := io.ReadAll(condResp.Body)
		_ = condResp.Body.Close()
		if condResp.StatusCode != http.StatusNotModified || len(condBody) != 0 {
			t.Fatalf("conditional GET %s status=%d len=%d, want 304 empty", p, condResp.StatusCode, len(condBody))
		}
	}

	// 3. Create room + join player to get both sq_host and sq_player cookies.
	createResp, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true}`))
	if err != nil {
		t.Fatalf("POST /api/rooms: %v", err)
	}
	var created struct {
		RoomCode  string `json:"room_code"`
		HostToken string `json:"host_token"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()
	var hostCookie *http.Cookie
	for _, c := range createResp.Cookies() {
		if c.Name == auth.HostCookieName {
			hostCookie = c
		}
	}
	if hostCookie == nil {
		t.Fatal("missing host cookie")
	}

	joinResp, err := http.Post(srv.URL+"/api/rooms/"+created.RoomCode+"/join", "application/json", strings.NewReader(`{"name":"Ada"}`))
	if err != nil {
		t.Fatalf("POST join: %v", err)
	}
	var joined struct {
		PlayerToken string `json:"player_token"`
	}
	_ = json.NewDecoder(joinResp.Body).Decode(&joined)
	_ = joinResp.Body.Close()
	var playerCookie *http.Cookie
	for _, c := range joinResp.Cookies() {
		if c.Name == auth.PlayerCookieName {
			playerCookie = c
		}
	}
	if playerCookie == nil {
		t.Fatal("missing player cookie")
	}

	// 4. export.csv must reject ?token= query parameter (only Authorization Bearer or sq_host cookie allowed).
	qTokReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/rooms/"+created.RoomCode+"/export.csv?token="+url.QueryEscape(created.HostToken), nil)
	qTokResp, err := http.DefaultClient.Do(qTokReq)
	if err != nil {
		t.Fatalf("GET export.csv?token=: %v", err)
	}
	_ = qTokResp.Body.Close()
	if qTokResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("export.csv?token= status=%d, want 401", qTokResp.StatusCode)
	}

	// 5. Cookie-first WS with role=player selects sq_player even when sq_host cookie is also present (no role confusion),
	// and role=host authenticates via sq_host cookie without ?token= in URL.
	wsBase := strings.Replace(srv.URL, "http://", "ws://", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	readStateSync := func(conn *websocket.Conn) (game.StateSyncMsg, error) {
		for i := 0; i < 4; i++ {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return game.StateSyncMsg{}, err
			}
			var s game.StateSyncMsg
			if err := json.Unmarshal(raw, &s); err == nil && s.Type == "STATE_SYNC" {
				return s, nil
			}
		}
		return game.StateSyncMsg{}, fmt.Errorf("STATE_SYNC not received")
	}

	playerHdr := http.Header{}
	playerHdr.Add("Cookie", hostCookie.String())
	playerHdr.Add("Cookie", playerCookie.String())
	pConn, _, err := websocket.Dial(ctx, wsBase+"/ws?room="+created.RoomCode+"&role=player", &websocket.DialOptions{HTTPHeader: playerHdr})
	if err != nil {
		t.Fatalf("dial cookie player WS: %v", err)
	}
	defer pConn.CloseNow()
	pSync, err := readStateSync(pConn)
	if err != nil || pSync.IsHost || pSync.Self == nil || pSync.Self.Name != "Ada" {
		t.Fatalf("expected player StateSync (IsHost=false, Self=Ada), got err=%v sync=%+v", err, pSync)
	}

	hostHdr := http.Header{}
	hostHdr.Add("Cookie", hostCookie.String())
	hConn, _, err := websocket.Dial(ctx, wsBase+"/ws?room="+created.RoomCode+"&role=host", &websocket.DialOptions{HTTPHeader: hostHdr})
	if err != nil {
		t.Fatalf("dial cookie host WS: %v", err)
	}
	defer hConn.CloseNow()
	hSync, err := readStateSync(hConn)
	if err != nil || !hSync.IsHost {
		t.Fatalf("expected host StateSync (IsHost=true), got err=%v sync=%+v", err, hSync)
	}

	// 6. Global WS connection cap rejects excess upgrades with 503 Service Unavailable.
	oldCap := atomic.LoadInt32(&maxGlobalWSConns)
	atomic.StoreInt32(&maxGlobalWSConns, 2) // pConn + hConn already consume 2 slots
	defer atomic.StoreInt32(&maxGlobalWSConns, oldCap)

	_, capResp, capErr := websocket.Dial(ctx, wsBase+"/ws?room="+created.RoomCode+"&role=player", &websocket.DialOptions{HTTPHeader: playerHdr})
	if capErr == nil || capResp == nil || capResp.StatusCode != http.StatusServiceUnavailable {
		status := 0
		if capResp != nil {
			status = capResp.StatusCode
		}
		t.Fatalf("expected 503 when global WS cap reached, got status=%d err=%v", status, capErr)
	}
}

func TestSafeErrorResponsesAndBodyLimits(t *testing.T) {
	// 1. Safe IAP error sanitization hides raw internal network/URL errors.
	if got := safeIAPErrorMessage(fmt.Errorf("fetch IAP JWKs: dial tcp 10.0.0.5:443: i/o timeout")); got != "IAP verification unavailable" {
		t.Fatalf("expected generic IAP error message, got %q", got)
	}
	if got := safeIAPErrorMessage(auth.ErrIAPUnauthorized); got != auth.ErrIAPUnauthorized.Error() {
		t.Fatalf("expected sentinel ErrIAPUnauthorized message, got %q", got)
	}

	// 2. Sheet fetch error classification sanitizes transport errors and maps CSVTooLarge -> 413.
	if st, _ := classifySheetLoadError(fmt.Errorf("fetch Meta tab: %w", sheets.ErrCSVTooLarge)); st != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for ErrCSVTooLarge, got %d", st)
	}
	netErr := &url.Error{Op: "Get", URL: "https://internal.example:8443/secret", Err: context.DeadlineExceeded}
	st, msg := classifySheetLoadError(fmt.Errorf("fetch Meta tab: %w", netErr))
	if st != http.StatusBadGateway || strings.Contains(msg, "internal.example") || strings.Contains(msg, "8443") {
		t.Fatalf("expected sanitized 502 error, got status=%d msg=%q", st, msg)
	}

	// 3. handleJoinRoom returns 413 on oversized JSON body (> 4 KiB).
	signer, err := auth.NewSigner("body-limit-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	srv := httptest.NewServer(buildAppHandler(http.NewServeMux(), hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	createResp, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true}`))
	if err != nil {
		t.Fatalf("POST /api/rooms: %v", err)
	}
	var created struct {
		RoomCode string `json:"room_code"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&created)
	_ = createResp.Body.Close()

	bigJoin := `{"name":"` + strings.Repeat("a", 5000) + `"}`
	joinResp, err := http.Post(srv.URL+"/api/rooms/"+created.RoomCode+"/join", "application/json", strings.NewReader(bigJoin))
	if err != nil {
		t.Fatalf("POST oversized join: %v", err)
	}
	_ = joinResp.Body.Close()
	if joinResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized join status = %d, want 413", joinResp.StatusCode)
	}

	// 4. POST /api/rooms rejects oversized questions_csv with 413.
	bigCreate := `{"questions_csv":"` + strings.Repeat("a", sheets.MaxCSVBytes+10) + `"}`
	bigCreateResp, err := http.Post(srv.URL+"/api/rooms", "application/json", strings.NewReader(bigCreate))
	if err != nil {
		t.Fatalf("POST oversized create: %v", err)
	}
	_ = bigCreateResp.Body.Close()
	if bigCreateResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized create status = %d, want 413", bigCreateResp.StatusCode)
	}
}
