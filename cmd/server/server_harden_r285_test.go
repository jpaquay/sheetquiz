package main

import (
	"bytes"
	"compress/gzip"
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

func TestServerHardenR285MultiHeaderAcceptEncodingRangeAndUpgrade(t *testing.T) {
	t.Run("hasNonEmptyHeader", func(t *testing.T) {
		if hasNonEmptyHeader(nil) {
			t.Fatal("nil slice should be false")
		}
		if hasNonEmptyHeader([]string{"", "   ", "\t"}) {
			t.Fatal("whitespace-only slice should be false")
		}
		if !hasNonEmptyHeader([]string{"", "bytes=0-3"}) {
			t.Fatal("slice with non-empty value should be true")
		}
	})

	payload := strings.Repeat("sheetquiz-r285-compress-body-", 16)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	})
	gzHandler := gzipMiddleware(inner)

	t.Run("gzipMiddleware joins multi-line Accept-Encoding", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/notes.txt", nil)
		req.Header.Add("Accept-Encoding", "br")
		req.Header.Add("Accept-Encoding", "gzip;q=0.8")
		rec := httptest.NewRecorder()
		gzHandler.ServeHTTP(rec, req)

		if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", got)
		}
		gr, err := gzip.NewReader(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatalf("gzip.NewReader: %v", err)
		}
		defer gr.Close()
		out, err := io.ReadAll(gr)
		if err != nil {
			t.Fatalf("read gunzipped body: %v", err)
		}
		if string(out) != payload {
			t.Fatalf("decoded body mismatch: len=%d want=%d", len(out), len(payload))
		}
	})

	t.Run("gzipMiddleware skips compression when no line accepts gzip", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/notes.txt", nil)
		req.Header.Add("Accept-Encoding", "br")
		req.Header.Add("Accept-Encoding", "deflate")
		rec := httptest.NewRecorder()
		gzHandler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("Content-Encoding = %q, want empty", got)
		}
	})

	t.Run("gzipMiddleware and serveStaticEntry inspect all Range lines", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/notes.txt", nil)
		req.Header.Add("Accept-Encoding", "gzip")
		req.Header.Add("Range", "")
		req.Header.Add("Range", "bytes=0-3")
		rec := httptest.NewRecorder()
		gzHandler.ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("expected Range request to bypass gzip, got Content-Encoding=%q", got)
		}

		entry := newStaticAssetEntry("app.js", []byte(payload))
		sReq := httptest.NewRequest(http.MethodGet, "/app.js", nil)
		sReq.Header.Add("Accept-Encoding", "gzip")
		sReq.Header.Add("Range", "   ")
		sReq.Header.Add("Range", "bytes=0-8")
		sRec := httptest.NewRecorder()
		serveStaticEntry(sRec, sReq, "app.js", entry)
		if sRec.Code != http.StatusPartialContent {
			t.Fatalf("serveStaticEntry status = %d, want 206", sRec.Code)
		}
		if sRec.Body.String() != payload[:9] {
			t.Fatalf("partial body = %q, want %q", sRec.Body.String(), payload[:9])
		}
		if got := sRec.Header().Get("Content-Encoding"); got != "" {
			t.Fatalf("partial response must not set Content-Encoding, got %q", got)
		}
	})

	t.Run("isWebSocketRequest multi-token and multi-line Upgrade", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			proto  string
			hdr    http.Header
			want   bool
		}{
			{
				name:   "multi_token_upgrade",
				method: http.MethodGet,
				path:   "/ws",
				hdr: http.Header{
					"Upgrade":    []string{"h2c, WebSocket"},
					"Connection": []string{"keep-alive, Upgrade"},
				},
				want: true,
			},
			{
				name:   "multi_line_upgrade_voice",
				method: http.MethodGet,
				path:   "/ws/voice",
				hdr: http.Header{
					"Upgrade":    []string{"h2c", "websocket"},
					"Connection": []string{"Upgrade"},
				},
				want: true,
			},
			{
				name:   "connect_websocket",
				method: http.MethodConnect,
				path:   "/ws",
				proto:  "websocket",
				want:   true,
			},
			{
				name:   "non_ws_path_rejected",
				method: http.MethodGet,
				path:   "/api/healthz",
				hdr: http.Header{
					"Upgrade":    []string{"websocket"},
					"Connection": []string{"Upgrade"},
				},
				want: false,
			},
			{
				name:   "missing_connection_upgrade",
				method: http.MethodGet,
				path:   "/ws",
				hdr: http.Header{
					"Upgrade": []string{"h2c, websocket"},
				},
				want: false,
			},
			{
				name:   "post_method_rejected",
				method: http.MethodPost,
				path:   "/ws",
				hdr: http.Header{
					"Upgrade":    []string{"websocket"},
					"Connection": []string{"Upgrade"},
				},
				want: false,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := httptest.NewRequest(tc.method, tc.path, nil)
				if tc.proto != "" {
					r.Proto = tc.proto
				}
				for k, vals := range tc.hdr {
					for _, v := range vals {
						r.Header.Add(k, v)
					}
				}
				if got := isWebSocketRequest(r); got != tc.want {
					t.Fatalf("isWebSocketRequest = %v, want %v", got, tc.want)
				}
			})
		}

		// Verify gzipMiddleware does not wrap multi-token WS upgrade responses.
		var sawWrapped bool
		wsReq := httptest.NewRequest(http.MethodGet, "/ws", nil)
		wsReq.Header.Set("Accept-Encoding", "gzip")
		wsReq.Header.Set("Upgrade", "h2c, websocket")
		wsReq.Header.Set("Connection", "keep-alive, Upgrade")
		rec := httptest.NewRecorder()
		gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, sawWrapped = w.(*gzipResponseWriter)
			w.WriteHeader(http.StatusUnauthorized)
		})).ServeHTTP(rec, wsReq)
		if sawWrapped {
			t.Fatal("gzipMiddleware must not wrap multi-token websocket upgrade request")
		}
	})
}

func TestServerHardenR285HostProxyHeaderScrubAndRedirectEdges(t *testing.T) {
	var (
		gotSpoofHeader string
		gotProxyJWT    string
		gotProxyAuth   string
		gotFwdProto    string
		gotFwdHost     string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSpoofHeader = r.Header.Get("X-SheetQuiz-Custom")
		gotProxyJWT = r.Header.Get(auth.ProxyIAPAssertionHeader)
		gotProxyAuth = r.Header.Get(auth.ProxyAuthHeader)
		gotFwdProto = r.Header.Get("X-Forwarded-Proto")
		gotFwdHost = r.Header.Get("X-Forwarded-Host")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	targetURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("url.Parse: %v", err)
	}
	secret := []byte("r285-dummy-proxy-secret-bytes-012345")
	proxy := newHostProxyHandler(targetURL, auth.NewIAPVerifier(auth.IAPConfig{Required: false}), secret)

	// Single IAP assertion is signed and spoofed x-sheetquiz-* headers are scrubbed.
	req := httptest.NewRequest(http.MethodGet, "/host", nil)
	req.Host = "quiz.example.test"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-SheetQuiz-Custom", "spoofed")
	req.Header.Set(auth.ProxyAuthHeader, "spoofed-auth")
	req.Header.Set(auth.IAPAssertionHeader, "dummy.iap.jwt")
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("proxy code = %d, want 200", rec.Code)
	}
	if gotSpoofHeader != "" {
		t.Fatalf("spoofed X-SheetQuiz-Custom leaked: %q", gotSpoofHeader)
	}
	if gotProxyJWT != "dummy.iap.jwt" {
		t.Fatalf("proxied JWT = %q, want dummy.iap.jwt", gotProxyJWT)
	}
	if !auth.VerifyProxyAssertion(secret, gotProxyJWT, gotProxyAuth, time.Now().UTC()) {
		t.Fatalf("invalid proxy assertion signature: %q", gotProxyAuth)
	}
	if gotFwdProto != "https" || gotFwdHost != "quiz.example.test" {
		t.Fatalf("forwarded headers = proto:%q host:%q", gotFwdProto, gotFwdHost)
	}

	// Duplicate IAP assertion headers must NOT be signed/forwarded as ProxyIAPAssertionHeader.
	gotProxyJWT, gotProxyAuth = "", ""
	dupReq := httptest.NewRequest(http.MethodGet, "/host", nil)
	dupReq.Header.Add(auth.IAPAssertionHeader, "first.jwt")
	dupReq.Header.Add(auth.IAPAssertionHeader, "second.jwt")
	dupRec := httptest.NewRecorder()
	proxy.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK {
		t.Fatalf("dup proxy code = %d, want 200", dupRec.Code)
	}
	if gotProxyJWT != "" || gotProxyAuth != "" {
		t.Fatalf("duplicate IAP header must not be signed: jwt=%q auth=%q", gotProxyJWT, gotProxyAuth)
	}

	// Trailing-slash redirects stay strictly relative to host.
	redirCases := []struct {
		target string
		want   string
	}{
		{"/host/", "../host"},
		{"/host/a/b", "../../host"},
		{"/host//example.net?x=1", "../../host?x=1"},
	}
	for _, tc := range redirCases {
		r := httptest.NewRequest(http.MethodGet, tc.target, nil)
		w := httptest.NewRecorder()
		handleHostTrailingSlashRedirect(w, r)
		if w.Code != http.StatusMovedPermanently {
			t.Fatalf("%s status = %d, want 301", tc.target, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != tc.want {
			t.Fatalf("%s Location = %q, want %q", tc.target, loc, tc.want)
		}
	}
}

func TestServerHardenR285CreateRoomMultipartAndExportCSVEdges(t *testing.T) {
	hub := game.NewHub(time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r285-dummy-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	// Invalid multipart default_time_sec returns 422.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("default_time_sec", "not-an-int")
	_ = mw.WriteField("questions", "question,option_a,option_b,correct_option\nQ1,A,B,A\n")
	_ = mw.Close()

	reqBad := httptest.NewRequest(http.MethodPost, "/api/rooms", &buf)
	reqBad.Header.Set("Content-Type", mw.FormDataContentType())
	recBad := httptest.NewRecorder()
	handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "")(recBad, reqBad)
	if recBad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad default_time_sec status = %d, want 422 (body=%s)", recBad.Code, recBad.Body.String())
	}

	// Unsafe header character in google_access_token fails closed with 401.
	badTokBody := `{"sheet_url":"https://docs.google.com/spreadsheets/d/abcdefghijklmnopqrstuvwx/edit","google_access_token":"bad\r\ntoken"}`
	reqTok := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(badTokBody))
	reqTok.Header.Set("Content-Type", "application/json")
	recTok := httptest.NewRecorder()
	handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "")(recTok, reqTok)
	if recTok.Code != http.StatusUnauthorized || !strings.Contains(recTok.Body.String(), "google_picker_token_expired") {
		t.Fatalf("unsafe token status=%d body=%s", recTok.Code, recTok.Body.String())
	}

	// Export CSV role checks and formula sanitization.
	spec := sheets.DemoQuiz()
	room, err := hub.CreateRoom(spec)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	player, _, err := room.JoinOrReclaimPlayer(t.Context(), "=SUM(1,2)", "")
	if err != nil {
		t.Fatalf("JoinOrReclaimPlayer: %v", err)
	}
	exportHandler := handleExportRoomCSV(hub, signer)

	// Unauthenticated -> 401.
	rNoAuth := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	rNoAuth.SetPathValue("code", room.Code)
	wNoAuth := httptest.NewRecorder()
	exportHandler(wNoAuth, rNoAuth)
	if wNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth export status = %d, want 401", wNoAuth.Code)
	}

	// Player cookie -> 403.
	rPlayer := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	rPlayer.SetPathValue("code", room.Code)
	rPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(room.Code, player.ID)})
	wPlayer := httptest.NewRecorder()
	exportHandler(wPlayer, rPlayer)
	if wPlayer.Code != http.StatusForbidden {
		t.Fatalf("player export status = %d, want 403", wPlayer.Code)
	}

	// Host Bearer token -> 200 with formula cell prefixed by single quote and no-store.
	rHost := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
	rHost.SetPathValue("code", room.Code)
	rHost.Header.Set("Authorization", "Bearer "+signer.SignHost(room.Code))
	wHost := httptest.NewRecorder()
	exportHandler(wHost, rHost)
	if wHost.Code != http.StatusOK {
		t.Fatalf("host export status = %d, want 200", wHost.Code)
	}
	if wHost.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", wHost.Header().Get("Cache-Control"))
	}
	if !strings.Contains(wHost.Body.String(), "'=SUM(1,2)") {
		t.Fatalf("expected sanitized formula cell in CSV, got:\n%s", wHost.Body.String())
	}

	// sanitizeFilenameCode bounds and fallback.
	if got := sanitizeFilenameCode("!!!---"); got != "ROOM" {
		t.Fatalf("sanitizeFilenameCode empty fallback = %q, want ROOM", got)
	}
	if got := sanitizeFilenameCode(strings.Repeat("AB", 25)); len(got) != 32 {
		t.Fatalf("sanitizeFilenameCode length = %d, want 32", len(got))
	}
}

func TestServerHardenR285DecodeWSInboundAndOriginGuards(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantOK     bool
		wantChoice int
		wantQIdx   int
	}{
		{"omitted_choice_becomes_minus1", `{"type":"PLAYER_ANSWER","question_index":2}`, true, -1, 2},
		{"null_choice_becomes_minus1", `{"type":"PLAYER_ANSWER","question_index":1,"choice":null}`, true, -1, 1},
		{"zero_choice_preserved", `{"type":"PLAYER_ANSWER","question_index":0,"choice":0}`, true, 0, 0},
		{"missing_question_index_rejected", `{"type":"PLAYER_ANSWER","choice":1}`, false, 0, 0},
		{"null_question_index_rejected", `{"type":"PLAYER_ANSWER","question_index":null,"choice":1}`, false, 0, 0},
		{"invalid_json_rejected", `{broken`, false, 0, 0},
		{"non_answer_preserves_fields", `{"type":"HOST_NEXT","question_index":3,"choice":2}`, true, 2, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, ok := decodeWSInbound([]byte(tc.raw))
			if ok != tc.wantOK {
				t.Fatalf("decodeWSInbound ok=%v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if msg.Choice != tc.wantChoice || msg.QuestionIndex != tc.wantQIdx {
				t.Fatalf("got (q=%d, choice=%d), want (q=%d, choice=%d)", msg.QuestionIndex, msg.Choice, tc.wantQIdx, tc.wantChoice)
			}
		})
	}

	guard := csrfOriginGuard([]string{"allowed.example.test"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))

	// Duplicate Origin blocked.
	rDup := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rDup.Host = "allowed.example.test"
	rDup.Header.Add("Origin", "https://allowed.example.test")
	rDup.Header.Add("Origin", "https://evil.example.test")
	wDup := httptest.NewRecorder()
	guard.ServeHTTP(wDup, rDup)
	if wDup.Code != http.StatusForbidden {
		t.Fatalf("duplicate Origin status = %d, want 403", wDup.Code)
	}

	// Null Origin blocked.
	rNull := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rNull.Header.Set("Origin", "null")
	wNull := httptest.NewRecorder()
	guard.ServeHTTP(wNull, rNull)
	if wNull.Code != http.StatusForbidden {
		t.Fatalf("null Origin status = %d, want 403", wNull.Code)
	}

	// HTTPS request with http:// Origin blocked.
	rDowngrade := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rDowngrade.Host = "allowed.example.test"
	rDowngrade.RemoteAddr = "127.0.0.1:4000"
	rDowngrade.Header.Set("X-Forwarded-Proto", "https")
	rDowngrade.Header.Set("Origin", "http://allowed.example.test")
	wDowngrade := httptest.NewRecorder()
	guard.ServeHTTP(wDowngrade, rDowngrade)
	if wDowngrade.Code != http.StatusForbidden {
		t.Fatalf("downgraded Origin status = %d, want 403", wDowngrade.Code)
	}

	// Cross-site Sec-Fetch-Site without Origin blocked.
	rFetch := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rFetch.Header.Set("Sec-Fetch-Site", "cross-site")
	wFetch := httptest.NewRecorder()
	guard.ServeHTTP(wFetch, rFetch)
	if wFetch.Code != http.StatusForbidden {
		t.Fatalf("cross-site Sec-Fetch-Site status = %d, want 403", wFetch.Code)
	}

	// Trusted proxy single X-Forwarded-Host allowed.
	rOK := httptest.NewRequest(http.MethodPost, "/api/rooms", nil)
	rOK.Host = "internal.local"
	rOK.RemoteAddr = "127.0.0.1:5000"
	rOK.Header.Set("X-Forwarded-Host", "front.example.test")
	rOK.Header.Set("X-Forwarded-Proto", "https")
	rOK.Header.Set("Origin", "https://front.example.test")
	wOK := httptest.NewRecorder()
	guard.ServeHTTP(wOK, rOK)
	if wOK.Code != http.StatusNoContent {
		t.Fatalf("trusted X-Forwarded-Host Origin status = %d, want 204", wOK.Code)
	}
}

func TestServerHardenR285ConcurrentMiddlewareStaticAndLimiterRace(t *testing.T) {
	hashes := map[string]string{"app.js": "abc123def456"}
	asset := newStaticAssetEntry("app.js", []byte(strings.Repeat("console.log('r285');", 20)))
	store := &staticAssetStore{
		index: asset,
		files: map[string]*staticAssetEntry{"app.js": asset},
	}
	handler := securityHeadersMiddleware(
		buildContentSecurityPolicy(true, true, false),
		cacheControlMiddlewareWithHashes(
			hashes,
			gzipMiddleware(store.handleFS(nil)),
		),
	)
	limiter := newIPRateLimiterWithCap(5, time.Second, 32)
	limit := int32(8)
	tracker := &wsConnTracker{limit: &limit}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				req := httptest.NewRequest(http.MethodGet, "/app.js?v=abc123def456", nil)
				req.RemoteAddr = "127.0.0.1:9000"
				req.Header.Add("Accept-Encoding", "br")
				req.Header.Add("Accept-Encoding", "gzip")
				if i%4 == 0 {
					req.Header.Add("Range", "")
					req.Header.Add("Range", "bytes=0-9")
				}
				if i%5 == 0 {
					req.Header.Set("If-None-Match", asset.etag)
				}
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				_ = clientIP(req)
				_ = limiter.Allow("198.51.100." + string(rune('0'+(id+i)%9)))
				if tracker.acquire() {
					tracker.release()
				}
			}
		}(g)
	}
	wg.Wait()
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("tracker active = %d, want 0", got)
	}
}
