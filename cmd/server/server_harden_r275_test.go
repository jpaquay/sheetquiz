package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestServerHardenR275HostTrailingSlashRedirectAndConfigParsers(t *testing.T) {
	t.Run("handleHostTrailingSlashRedirect emits relative 301 and preserves query", func(t *testing.T) {
		cases := []struct {
			target string
			want   string
		}{
			{"/host/", "../host"},
			{"/host/?room=ABC1&mode=fast", "../host?room=ABC1&mode=fast"},
			{"/host/sub/", "../../host"},
			{"/host/a/b/c?x=1", "../../../host?x=1"},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			rec := httptest.NewRecorder()
			handleHostTrailingSlashRedirect(rec, req)
			if rec.Code != http.StatusMovedPermanently {
				t.Fatalf("%s: got status %d, want 301", tc.target, rec.Code)
			}
			if got := rec.Header().Get("Location"); got != tc.want {
				t.Fatalf("%s: got Location %q, want %q", tc.target, got, tc.want)
			}
		}
	})

	t.Run("isLocalHTTPMode respects https prefixes", func(t *testing.T) {
		if !isLocalHTTPMode("", "") {
			t.Fatal("empty URLs should allow local HTTP mode")
		}
		if !isLocalHTTPMode("http://localhost:8080", "http://127.0.0.1:8081") {
			t.Fatal("plain http URLs should allow local HTTP mode")
		}
		if isLocalHTTPMode("  HTTPS://quiz.example.invalid", "") {
			t.Fatal("https publicBaseURL must disable insecure WS")
		}
		if isLocalHTTPMode("http://localhost:8080", "https://host.example.invalid") {
			t.Fatal("https hostBaseURL must disable insecure WS")
		}
	})

	t.Run("GA measurement ID and cookie domain parsers enforce strict patterns", func(t *testing.T) {
		if got := parseGAMeasurementID(" g-ab123456 "); got != "G-AB123456" {
			t.Fatalf("valid GA ID got %q", got)
		}
		for _, bad := range []string{"", "UA-12345-1", "G-SHORT", "G-123456789012345", "G-ABC\"><script>"} {
			if got := parseGAMeasurementID(bad); got != "" {
				t.Fatalf("parseGAMeasurementID(%q) = %q, want empty", bad, got)
			}
		}
		if got := parseGACookieDomain(" .Example.Invalid "); got != "example.invalid" {
			t.Fatalf("valid GA domain got %q", got)
		}
		for _, bad := range []string{"", "localhost", "not..domain", "-bad.example.invalid", "a." + strings.Repeat("b", 64) + ".invalid"} {
			if got := parseGACookieDomain(bad); got != "" {
				t.Fatalf("parseGACookieDomain(%q) = %q, want empty", bad, got)
			}
		}
	})

	t.Run("allowedOriginPatterns drops wildcards strips schemes and deduplicates", func(t *testing.T) {
		got := allowedOriginPatterns(
			"https://Quiz.Example.Invalid/path",
			"https://host.example.invalid:8443",
			"*, *.example.invalid, quiz.example.invalid, https://extra.example.invalid/x, , host.example.invalid:8443, ://broken",
		)
		want := []string{"quiz.example.invalid", "host.example.invalid:8443", "extra.example.invalid"}
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("index %d: got %q, want %q", i, got[i], want[i])
			}
		}
	})

	t.Run("buildContentSecurityPolicy toggles analytics picker and ws safely", func(t *testing.T) {
		strict := buildContentSecurityPolicy(false, false, false)
		for _, mustHave := range []string{"default-src 'self'", "object-src 'none'", "frame-ancestors 'none'", "upgrade-insecure-requests"} {
			if !strings.Contains(strict, mustHave) {
				t.Fatalf("strict CSP missing %q: %s", mustHave, strict)
			}
		}
		if strings.Contains(strict, " ws:") || strings.Contains(strict, "frame-src") || strings.Contains(strict, "googletagmanager") {
			t.Fatalf("strict CSP leaked optional directives: %s", strict)
		}
		full := buildContentSecurityPolicy(true, true, true)
		for _, mustHave := range []string{" ws:", "frame-src 'self'", "googletagmanager.com", "data:", "https://docs.google.com"} {
			if !strings.Contains(full, mustHave) {
				t.Fatalf("full CSP missing %q: %s", mustHave, full)
			}
		}
	})
}

type r275InterimHandler struct {
	status int
	body   string
	ct     string
}

func (h r275InterimHandler) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Link", "</app.css>; rel=preload")
	w.WriteHeader(http.StatusEarlyHints)
	if h.ct != "" {
		w.Header().Set("Content-Type", h.ct)
	}
	w.WriteHeader(h.status)
	if h.body != "" {
		_, _ = io.WriteString(w, h.body)
	}
}

type r275EarlyHintsRecorder struct {
	header        http.Header
	interimCodes  []int
	finalCode     int
	wroteFinalHdr bool
	body          bytes.Buffer
}

func (r *r275EarlyHintsRecorder) Header() http.Header { return r.header }
func (r *r275EarlyHintsRecorder) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.interimCodes = append(r.interimCodes, code)
		return
	}
	if !r.wroteFinalHdr {
		r.wroteFinalHdr = true
		r.finalCode = code
	}
}
func (r *r275EarlyHintsRecorder) Write(p []byte) (int, error) {
	if !r.wroteFinalHdr {
		r.WriteHeader(http.StatusOK)
	}
	return r.body.Write(p)
}

func TestServerHardenR275Interim1xxGzipCacheAndSecurityHeaders(t *testing.T) {
	t.Run("interim 103 Early Hints does not lock gzip cache or security headers", func(t *testing.T) {
		payload := strings.Repeat("quiz-asset-content-line;", 40)
		inner := r275InterimHandler{status: http.StatusOK, body: payload, ct: "text/javascript; charset=utf-8"}
		hashes := map[string]string{"app.js": "abc123def456"}
		h := securityHeadersMiddleware("default-src 'self'", cacheControlMiddlewareWithHashes(hashes, gzipMiddleware(inner)))

		req := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/app.js?v=abc123def456", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.RemoteAddr = "127.0.0.1:12345"

		rec := &r275EarlyHintsRecorder{header: make(http.Header)}
		h.ServeHTTP(rec, req)

		if len(rec.interimCodes) != 1 || rec.interimCodes[0] != http.StatusEarlyHints || rec.finalCode != http.StatusOK {
			t.Fatalf("unexpected statuses interim=%v final=%d", rec.interimCodes, rec.finalCode)
		}
		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("expected gzip after 103 Early Hints, got %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
			t.Fatalf("unexpected Cache-Control %q", got)
		}
		if got := rec.Header().Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=31536000") {
			t.Fatalf("missing HSTS header: %q", got)
		}
		gr, err := gzip.NewReader(bytes.NewReader(rec.body.Bytes()))
		if err != nil {
			t.Fatalf("gzip reader: %v", err)
		}
		defer gr.Close()
		decompressed, err := io.ReadAll(gr)
		if err != nil || string(decompressed) != payload {
			t.Fatalf("decompressed mismatch err=%v len=%d", err, len(decompressed))
		}
	})

	t.Run("rejected WS upgrade gets no-store and security headers while 101 does not", func(t *testing.T) {
		rejectWS := securityHeadersMiddleware("default-src 'self'", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "forbidden", http.StatusForbidden)
		}))
		req := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/ws?room=ABCD", nil)
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Connection", "keep-alive, Upgrade")
		rec := httptest.NewRecorder()
		rejectWS.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got %d, want 403", rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("rejected WS Cache-Control = %q, want no-store", got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Fatalf("rejected WS missing X-Frame-Options, got %q", got)
		}

		sw := &securityHeadersResponseWriter{ResponseWriter: httptest.NewRecorder(), csp: "default-src 'self'"}
		ws := &wsSecurityHeadersWriter{securityHeadersResponseWriter: sw}
		ws.WriteHeader(http.StatusSwitchingProtocols)
		if got := ws.Header().Get("Cache-Control"); got != "" {
			t.Fatalf("101 Switching Protocols must not force Cache-Control, got %q", got)
		}
		if ws.applied {
			t.Fatal("101 Switching Protocols must not mark headers applied")
		}
	})

	t.Run("acceptsGzip handles q-value edge cases", func(t *testing.T) {
		cases := []struct {
			header string
			want   bool
		}{
			{"", false},
			{"gzip", true},
			{"gzip;q=0", false},
			{"gzip;q=0.0", false},
			{"gzip;q=0.0001", true},
			{"gzip;q=1", true},
			{"gzip;q=1.01", false},
			{"gzip;q=-0.5", false},
			{"gzip;q=NaN", false},
			{"gzip;q=bad", false},
			{"br, gzip;q=0", false},
			{"gzip;q=0, gzip;q=0.5", true},
		}
		for _, tc := range cases {
			if got := acceptsGzip(tc.header); got != tc.want {
				t.Fatalf("acceptsGzip(%q) = %v, want %v", tc.header, got, tc.want)
			}
		}
	})

	t.Run("serveStaticEntry handles Range HEAD and multi-header If-None-Match", func(t *testing.T) {
		body := []byte(strings.Repeat("0123456789abcdef", 20))
		store := buildStaticAssetStore(body, fstest.MapFS{
			"app.js": &fstest.MapFile{Data: body},
		})
		h := store.handleFS(nil)

		// Range request bypasses gzip and returns 206 Partial Content.
		rangeReq := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		rangeReq.Header.Set("Accept-Encoding", "gzip")
		rangeReq.Header.Set("Range", "bytes=0-7")
		rangeRec := httptest.NewRecorder()
		h.ServeHTTP(rangeRec, rangeReq)
		if rangeRec.Code != http.StatusPartialContent {
			t.Fatalf("Range got %d, want 206", rangeRec.Code)
		}
		if rangeRec.Header().Get("Content-Encoding") == "gzip" {
			t.Fatal("Range response must not be gzip encoded")
		}
		if got := rangeRec.Body.String(); got != "01234567" {
			t.Fatalf("Range body = %q, want 01234567", got)
		}

		// HEAD omits body while reporting Content-Length.
		headReq := httptest.NewRequest(http.MethodHead, "/app.js", nil)
		headRec := httptest.NewRecorder()
		h.ServeHTTP(headRec, headReq)
		if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Length") == "" {
			t.Fatalf("HEAD invalid: code=%d body=%d cl=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Length"))
		}

		// Multi-header weak If-None-Match matches ETag.
		etag := store.files["app.js"].etag
		inmReq := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		inmReq.Header.Add("If-None-Match", `"unrelated"`)
		inmReq.Header.Add("If-None-Match", "W/"+etag)
		inmRec := httptest.NewRecorder()
		h.ServeHTTP(inmRec, inmReq)
		if inmRec.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match got %d, want 304", inmRec.Code)
		}
	})
}

func TestServerHardenR275AuthMeGetPlayerSessionAndCreateRoomSSRF(t *testing.T) {
	signer, err := auth.NewSigner("r275-server-test-secret-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	oauthMgr, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{
		ClientID:     "dummy-client-id-r275",
		ClientSecret: "dummy-client-sec-r275",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	picker := pickerConfig{
		ClientID: "dummy-picker-client-r275",
		APIKey:   "dummy-picker-val-r275",
		AppID:    "1234567890",
	}

	t.Run("handleAuthMe hides picker and OAuth state when IAP denies access", func(t *testing.T) {
		iap := auth.NewIAPVerifier(auth.IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: auth.ParseAdminEmails("admin@example.invalid"),
		})
		h := handleAuthMe(iap, oauthMgr, picker, "https://host.example.invalid")
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d, want 200", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if body["is_admin"] != false || body["picker_configured"] != false || body["google_connected"] != false {
			t.Fatalf("unexpected non-admin response: %#v", body)
		}
		if _, leaked := body["picker_api_key"]; leaked {
			t.Fatalf("picker_api_key leaked to unauthenticated caller: %#v", body)
		}
	})

	t.Run("handleGetPlayerSession isolates roles rooms and refreshes valid cookie", func(t *testing.T) {
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		player, _, err := room.JoinOrReclaimPlayer(t.Context(), "PlayerOne", "")
		if err != nil {
			t.Fatalf("JoinOrReclaimPlayer: %v", err)
		}
		h := handleGetPlayerSession(hub, signer)

		checkInactive := func(label string, cookieVal string) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
			req.SetPathValue("code", room.Code)
			if cookieVal != "" {
				req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: cookieVal})
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s decode: %v", label, err)
			}
			if out["active"] != false {
				t.Fatalf("%s: expected active=false, got %#v", label, out)
			}
		}

		checkInactive("missing cookie", "")
		checkInactive("host token in player cookie", signer.SignHost(room.Code))
		checkInactive("wrong room player token", signer.SignPlayer("ZZZZ", player.ID))
		checkInactive("non-existent player", signer.SignPlayer(room.Code, "missing-player-id"))

		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
		req.SetPathValue("code", room.Code)
		req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(room.Code, player.ID)})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("valid decode: %v", err)
		}
		if out["active"] != true || out["player_id"] != player.ID || out["room_code"] != room.Code {
			t.Fatalf("expected active session for %s, got %#v", player.ID, out)
		}
		if len(rec.Result().Cookies()) == 0 {
			t.Fatal("expected refreshed player cookie")
		}
	})

	t.Run("handleCreateRoom rejects SSRF targets offline and clamps demo lang", func(t *testing.T) {
		var canaryHits atomic.Int32
		canary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			canaryHits.Add(1)
			http.Error(w, "should not be reached", http.StatusTeapot)
		}))
		defer canary.Close()

		h := handleCreateRoom(hub, signer, nil, oauthMgr, picker, "https://quiz.example.invalid")

		ssrfURLs := []string{
			canary.URL + "/export.csv",
			"http://127.0.0.1:1/sheet",
			"http://169.254.169.254/latest/meta-data/",
			"http://[::1]:8080/sheet",
			"file:///etc/passwd",
			"https://example.invalid/spreadsheets/d/abc123",
		}
		for _, target := range ssrfURLs {
			body, _ := json.Marshal(map[string]any{"sheet_url": target})
			req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code < 400 || rec.Code >= 500 {
				t.Fatalf("SSRF target %q got status %d (body=%s), want 4xx", target, rec.Code, rec.Body.String())
			}
		}
		if hits := canaryHits.Load(); hits != 0 {
			t.Fatalf("local canary server received %d SSRF requests", hits)
		}

		// Oversized lang falls back cleanly in demo mode.
		demoBody, _ := json.Marshal(map[string]any{"demo": true, "lang": strings.Repeat("x", maxLangLen+10)})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(demoBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("demo with oversized lang got %d (body=%s), want 201", rec.Code, rec.Body.String())
		}
	})
}

func TestServerHardenR275ClientIPIPv6MaskXFFAndProxyOriginGuards(t *testing.T) {
	t.Run("clientIP walks XFF right-to-left skips internal and masks IPv6 /64", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:9000"
		req.Header.Add("X-Forwarded-For", "198.51.100.1, 203.0.113.9")
		req.Header.Add("X-Forwarded-For", "not-an-ip, 100.64.0.1, 169.254.1.1, 224.0.0.1, 0.0.0.0, ::")
		if got := clientIP(req); got != "203.0.113.9" {
			t.Fatalf("clientIP got %q, want 203.0.113.9", got)
		}

		// IPv6 masked to /64 prefix.
		req6 := httptest.NewRequest(http.MethodGet, "/", nil)
		req6.RemoteAddr = "[::1]:9000"
		req6.Header.Set("X-Forwarded-For", "2001:db8:abcd:0012:ffff:eeee:dddd:0099, fe80::1")
		if got := clientIP(req6); got != "2001:db8:abcd:12::" {
			t.Fatalf("IPv6 masked clientIP got %q, want 2001:db8:abcd:12::", got)
		}

		// Untrusted peer ignores spoofed XFF.
		untrusted := httptest.NewRequest(http.MethodGet, "/", nil)
		untrusted.RemoteAddr = "198.51.100.55:4444"
		untrusted.Header.Set("X-Forwarded-For", "203.0.113.77")
		if got := clientIP(untrusted); got != "198.51.100.55" {
			t.Fatalf("untrusted clientIP got %q, want 198.51.100.55", got)
		}

		// Internal proxy IP matrix without LAN literals.
		for _, internal := range []string{"127.0.0.1", "::1", "100.64.0.1", "169.254.10.20", "fe80::1", "224.0.0.1", "0.0.0.0", "::"} {
			if !isInternalProxyIP(net.ParseIP(internal)) {
				t.Fatalf("expected %s to be internal", internal)
			}
		}
		if isInternalProxyIP(net.ParseIP("198.51.100.10")) {
			t.Fatal("TEST-NET IP should not be classified as internal")
		}
	})

	t.Run("csrfOriginGuard enforces proxy host HTTPS downgrade and Sec-Fetch-Site", func(t *testing.T) {
		okHandler := csrfOriginGuard([]string{"allowed.example.invalid"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))

		// Empty RemoteAddr must NOT trust X-Forwarded-Host in isTrustedOriginHost.
		rEmpty := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rEmpty.Host = "internal.local"
		rEmpty.RemoteAddr = ""
		rEmpty.Header.Set("X-Forwarded-Host", "proxy.example.invalid")
		rEmpty.Header.Set("Origin", "https://proxy.example.invalid")
		rec := httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rEmpty)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("empty RemoteAddr trusting X-Forwarded-Host got %d, want 403", rec.Code)
		}

		// Duplicate X-Forwarded-Host rejected.
		rDupXFH := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rDupXFH.Host = "internal.local"
		rDupXFH.RemoteAddr = "127.0.0.1:8080"
		rDupXFH.Header.Add("X-Forwarded-Host", "proxy.example.invalid")
		rDupXFH.Header.Add("X-Forwarded-Host", "other.example.invalid")
		rDupXFH.Header.Set("Origin", "https://proxy.example.invalid")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rDupXFH)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("duplicate X-Forwarded-Host got %d, want 403", rec.Code)
		}

		// Comma-separated X-Forwarded-Host rejected.
		rCommaXFH := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rCommaXFH.Host = "internal.local"
		rCommaXFH.RemoteAddr = "127.0.0.1:8080"
		rCommaXFH.Header.Set("X-Forwarded-Host", "proxy.example.invalid, evil.example.invalid")
		rCommaXFH.Header.Set("Origin", "https://proxy.example.invalid")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rCommaXFH)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("comma X-Forwarded-Host got %d, want 403", rec.Code)
		}

		// HTTPS downgrade rejected even if host matches X-Forwarded-Host.
		rDowngrade := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rDowngrade.Host = "internal.local"
		rDowngrade.RemoteAddr = "127.0.0.1:8080"
		rDowngrade.Header.Set("X-Forwarded-Proto", "https")
		rDowngrade.Header.Set("X-Forwarded-Host", "proxy.example.invalid")
		rDowngrade.Header.Set("Origin", "http://proxy.example.invalid")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rDowngrade)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("HTTPS downgrade got %d, want 403", rec.Code)
		}

		// Duplicate Origin headers blocked.
		rDupOrigin := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rDupOrigin.Host = "allowed.example.invalid"
		rDupOrigin.Header.Add("Origin", "https://allowed.example.invalid")
		rDupOrigin.Header.Add("Origin", "https://evil.example.invalid")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rDupOrigin)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("duplicate Origin got %d, want 403", rec.Code)
		}

		// Sec-Fetch-Site: cross-site without Origin blocked; same-origin allowed.
		rCrossSite := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rCrossSite)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("Sec-Fetch-Site cross-site got %d, want 403", rec.Code)
		}
		rSameOrigin := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
		rSameOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
		rec = httptest.NewRecorder()
		okHandler.ServeHTTP(rec, rSameOrigin)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("Sec-Fetch-Site same-origin got %d, want 204", rec.Code)
		}
	})

	t.Run("setHeaderOnce collapses duplicates and deletes blank values", func(t *testing.T) {
		h := http.Header{}
		h.Add("X-Test", "first")
		h.Add("X-Test", "   ")
		h.Add("X-Test", " second ")
		setHeaderOnce(h, "X-Test", "fallback")
		if vals := h.Values("X-Test"); len(vals) != 1 || vals[0] != "second" {
			t.Fatalf("got %#v, want [\"second\"]", vals)
		}
		h.Set("Strict-Transport-Security", "   ")
		setHeaderOnce(h, "Strict-Transport-Security", "")
		if vals := h.Values("Strict-Transport-Security"); len(vals) != 0 {
			t.Fatalf("expected header deleted, got %#v", vals)
		}
	})
}

func TestServerHardenR275ConcurrentLimiterSessionAndOriginRace(t *testing.T) {
	limiter := newIPRateLimiterWithCap(4, time.Minute, 16)
	var clockNs atomic.Int64
	clockNs.Store(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC).UnixNano())
	limiter.nowFn = func() time.Time { return time.Unix(0, clockNs.Load()) }

	var limit int32 = 8
	tracker := &wsConnTracker{limit: &limit}

	signer, err := auth.NewSigner("r275-concurrent-secret-key-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	player, _, err := room.JoinOrReclaimPlayer(t.Context(), "ConcurrentPlayer", "")
	if err != nil {
		t.Fatalf("JoinOrReclaimPlayer: %v", err)
	}
	sessionHandler := handleGetPlayerSession(hub, signer)
	csrfHandler := csrfOriginGuard([]string{"quiz.example.invalid"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	playerTok := signer.SignPlayer(room.Code, player.ID)

	const workers = 12
	const iters = 30
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				if i%5 == 0 {
					clockNs.Add(int64(20 * time.Second))
				}
				ipKey := "198.51.100." + string(rune('1'+(id+i)%9))
				_ = limiter.Allow(ipKey)

				if tracker.acquire() {
					tracker.release()
				}

				req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
				req.SetPathValue("code", room.Code)
				req.RemoteAddr = "127.0.0.1:8080"
				req.Header.Set("X-Forwarded-For", "203.0.113.5, 100.64.0.1")
				req.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
				_ = clientIP(req)
				rec := httptest.NewRecorder()
				sessionHandler.ServeHTTP(rec, req)

				creq := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
				creq.Host = "quiz.example.invalid"
				creq.Header.Set("Origin", "https://quiz.example.invalid")
				crec := httptest.NewRecorder()
				csrfHandler.ServeHTTP(crec, creq)
			}
		}(w)
	}
	wg.Wait()
	if tracker.active.Load() != 0 {
		t.Fatalf("expected tracker active count 0, got %d", tracker.active.Load())
	}
}
