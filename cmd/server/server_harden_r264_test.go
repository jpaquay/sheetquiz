package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func r264IssueOAuthCookie(t *testing.T, oauth *auth.GoogleOAuth, accessToken, email string) *http.Cookie {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": accessToken,
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          email,
				"email_verified": true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := auth.GoogleOAuthConfig{
		ClientID:     "r264-client-id",
		ClientSecret: "r264-client-secret",
		CookieKey:    []byte("r264-oauth-cookie-key-32bytes!!!"),
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo",
		RevokeURL:    srv.URL + "/revoke",
	}
	if oauth == nil {
		var err error
		oauth, err = auth.NewGoogleOAuth(cfg)
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
	}

	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
	startRec := httptest.NewRecorder()
	oauth.HandleStart(nil)(startRec, startReq)
	if startRec.Code != http.StatusFound {
		t.Fatalf("HandleStart status=%d, want 302", startRec.Code)
	}
	loc, err := url.Parse(startRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	state := loc.Query().Get("state")
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name != "" {
			stateCookie = c
			break
		}
	}
	if stateCookie == nil {
		t.Fatal("missing OAuth state cookie")
	}

	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?code=r264-code&state="+url.QueryEscape(state), nil)
	cbReq.AddCookie(stateCookie)
	cbRec := httptest.NewRecorder()
	oauth.HandleCallback(nil)(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || !strings.Contains(cbRec.Header().Get("Location"), "oauth=connected") {
		t.Fatalf("HandleCallback status=%d loc=%q, want 302 oauth=connected", cbRec.Code, cbRec.Header().Get("Location"))
	}
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == auth.GoogleOAuthCookieName && c.Value != "" {
			return c
		}
	}
	t.Fatal("missing OAuth session cookie")
	return nil
}

func TestServerHardenR264CreateRoomPickerOAuthAndMetaCSVEdges(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r264-server-test-secret-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	t.Cleanup(func() { hub.Close() })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "r264-tok-\u00e9",
				"expires_in":   3600,
				"token_type":   "Bearer",
			})
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.test",
				"email_verified": true,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	oauth, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{
		ClientID:     "r264-client",
		ClientSecret: "r264-secret",
		CookieKey:    []byte("r264-oauth-key-material-32bytes!"),
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo",
		RevokeURL:    srv.URL + "/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	picker := pickerConfig{ClientID: "r264-p-client", APIKey: "r264-dummy-key", AppID: "123456"}
	handler := handleCreateRoom(hub, signer, nil, oauth, picker, "https://quiz.example.test")
	validSheetID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdef"

	t.Run("missing sheet_url and questions_csv returns 400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
		}
	})

	t.Run("picker invalid bearer takes precedence over oauth cookie without clearing it", func(t *testing.T) {
		sessCookie := r264IssueOAuthCookie(t, oauth, "r264-tok-\u00e9", "host@example.test")
		body := `{"sheet_url":"` + validSheetID + `","google_access_token":"bad token with space"}`
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sessCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "google_picker_token_expired") {
			t.Fatalf("status=%d body=%s, want 401 google_picker_token_expired", rec.Code, rec.Body.String())
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.GoogleOAuthCookieName && c.MaxAge < 0 {
				t.Fatalf("picker error must not clear OAuth session cookie: %+v", c)
			}
		}
	})

	t.Run("oauth session with non-ascii token fails closed and clears cookie", func(t *testing.T) {
		sessCookie := r264IssueOAuthCookie(t, oauth, "r264-tok-\u00e9", "host@example.test")
		body := `{"sheet_url":"` + validSheetID + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sessCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "google_oauth_expired") {
			t.Fatalf("status=%d body=%s, want 401 google_oauth_expired", rec.Code, rec.Body.String())
		}
		cleared := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.GoogleOAuthCookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("expected OAuth session cookie to be cleared on google_oauth_expired")
		}
	})

	t.Run("invalid sheet_url returns 422 offline", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"sheet_url":"http://example.invalid/sheet"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status=%d body=%s, want 422", rec.Code, rec.Body.String())
		}
	})

	t.Run("synthesizeMetaCSV quotes special chars and skips zero fields", func(t *testing.T) {
		if got, err := synthesizeMetaCSV("   ", "", 0); err != nil || got != "" {
			t.Fatalf("empty synthesizeMetaCSV=(%q,%v), want ('',nil)", got, err)
		}
		out, err := synthesizeMetaCSV("Title, \"Quoted\"\nLine2", "classic", 25)
		if err != nil {
			t.Fatalf("synthesizeMetaCSV: %v", err)
		}
		rows, err := csv.NewReader(strings.NewReader(out)).ReadAll()
		if err != nil || len(rows) != 2 {
			t.Fatalf("parse synthesized CSV rows=%d err=%v", len(rows), err)
		}
		if rows[1][0] != "Title, \"Quoted\"\nLine2" || rows[1][1] != "25" || rows[1][2] != "classic" {
			t.Fatalf("unexpected row: %#v", rows[1])
		}
	})

	t.Run("questions_csv with synthesized meta creates room and invalid csv returns 422", func(t *testing.T) {
		goodCSV := "question,option_a,option_b,correct_option\nWhat is 2+2?,3,4,B\n"
		payload, _ := json.Marshal(map[string]any{
			"questions_csv":    goodCSV,
			"title":            "R264 Quiz",
			"scoring_mode":     "standard",
			"default_time_sec": 30,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("status=%d body=%s, want 201", rec.Code, rec.Body.String())
		}

		badPayload, _ := json.Marshal(map[string]any{"questions_csv": "prompt,option_a\n\"unterminated"})
		badReq := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(badPayload))
		badReq.Header.Set("Content-Type", "application/json")
		badRec := httptest.NewRecorder()
		handler.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("invalid csv status=%d body=%s, want 422", badRec.Code, badRec.Body.String())
		}
	})
}

func TestServerHardenR264AuthMeExportClosedAndStaticAssetEdges(t *testing.T) {
	t.Parallel()

	signer, err := auth.NewSigner("r264-server-static-export-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	t.Cleanup(func() { hub.Close() })

	t.Run("handleAuthMe exposes connected oauth session without iap", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/token":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "r264-valid-ascii-tok",
					"expires_in":   3600,
					"token_type":   "Bearer",
				})
			case "/userinfo":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"email":          "operator@example.test",
					"email_verified": true,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		oauth, err := auth.NewGoogleOAuth(auth.GoogleOAuthConfig{
			ClientID:     "r264-cid",
			ClientSecret: "r264-csec",
			CookieKey:    []byte("r264-authme-cookie-key-32bytes!!"),
			AuthURL:      srv.URL + "/auth",
			TokenURL:     srv.URL + "/token",
			UserInfoURL:  srv.URL + "/userinfo",
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		sessCookie := r264IssueOAuthCookie(t, oauth, "r264-valid-ascii-tok", "operator@example.test")
		req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
		req.AddCookie(sessCookie)
		rec := httptest.NewRecorder()
		picker := pickerConfig{ClientID: "p-cid", APIKey: "p-dummy", AppID: "99"}
		handleAuthMe(nil, oauth, picker, "https://host.example.test")(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d, want 200", rec.Code)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if out["google_connected"] != true || out["google_email"] != "operator@example.test" || out["picker_configured"] != true {
			t.Fatalf("unexpected auth/me response: %#v", out)
		}
	})

	t.Run("handleExportRoomCSV returns 410 on closed room and sanitizes formula cells", func(t *testing.T) {
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		player, _, err := room.JoinOrReclaimPlayer(context.Background(), "=1+1", "")
		if err != nil {
			t.Fatalf("JoinOrReclaimPlayer: %v", err)
		}
		if player.ID == "" {
			t.Fatal("expected player ID")
		}
		hostTok := signer.SignHost(room.Code)

		expHandler := handleExportRoomCSV(hub, signer)
		req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
		req.SetPathValue("code", room.Code)
		req.Header.Set("Authorization", "Bearer "+hostTok)
		rec := httptest.NewRecorder()
		expHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("export status=%d body=%s, want 200", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "'=1+1") {
			t.Fatalf("expected formula-neutralized cell in CSV, got %q", rec.Body.String())
		}
		if disp := rec.Header().Get("Content-Disposition"); !strings.Contains(disp, sanitizeFilenameCode(room.Code)) {
			t.Fatalf("unexpected Content-Disposition: %q", disp)
		}

		room.Stop()
		closedReq := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
		closedReq.SetPathValue("code", room.Code)
		closedReq.Header.Set("Authorization", "Bearer "+hostTok)
		closedRec := httptest.NewRecorder()
		expHandler.ServeHTTP(closedRec, closedReq)
		if closedRec.Code != http.StatusGone {
			t.Fatalf("closed room export status=%d body=%s, want 410", closedRec.Code, closedRec.Body.String())
		}
	})

	t.Run("handleGetPlayerSession verifies cookies and rotates active token", func(t *testing.T) {
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		player, _, err := room.JoinOrReclaimPlayer(context.Background(), "PlayerOne", "")
		if err != nil {
			t.Fatalf("JoinOrReclaimPlayer: %v", err)
		}
		h := handleGetPlayerSession(hub, signer)

		cases := []struct {
			name   string
			cookie *http.Cookie
			active bool
		}{
			{"missing", nil, false},
			{"malformed", &http.Cookie{Name: auth.PlayerCookieName, Value: "bad-token"}, false},
			{"wrong_room", &http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer("ZZZZ99", player.ID)}, false},
			{"unknown_player", &http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(room.Code, "missing-pid")}, false},
			{"active_player", &http.Cookie{Name: auth.PlayerCookieName, Value: signer.SignPlayer(room.Code, player.ID)}, true},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/session", nil)
			req.SetPathValue("code", room.Code)
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status=%d, want 200", tc.name, rec.Code)
			}
			var out map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("%s: unmarshal: %v", tc.name, err)
			}
			if out["active"] != tc.active {
				t.Fatalf("%s: active=%v, want %v", tc.name, out["active"], tc.active)
			}
		}
	})

	t.Run("rewriteAssetURLs renderIndexHTML and ifNoneMatch edges", func(t *testing.T) {
		in := `<script src="./app.js"></script><link href="./missing.css"><script src="./app.js?v=keep"></script>`
		out := rewriteAssetURLs(in, map[string]string{"app.js": "abcdef123456", "empty.js": ""})
		want := `<script src="./app.js?v=abcdef123456"></script><link href="./missing.css"><script src="./app.js?v=keep"></script>`
		if out != want {
			t.Fatalf("rewriteAssetURLs=%q, want %q", out, want)
		}

		noGA := string(renderIndexHTML("invalid-id", ".example.test"))
		if strings.Contains(noGA, "sq-ga-id") || strings.Contains(noGA, analyticsPlaceholder) {
			t.Fatal("renderIndexHTML must strip placeholder and omit invalid GA id")
		}
		withGA := string(renderIndexHTML("g-abc123def", ".Example.Test"))
		if !strings.Contains(withGA, `content="G-ABC123DEF"`) || !strings.Contains(withGA, `content="example.test"`) {
			t.Fatalf("renderIndexHTML did not normalize GA id/domain properly")
		}

		if !ifNoneMatchMatches("*", `"abc"`) {
			t.Fatal("expected * to match")
		}
		if ifNoneMatchMatches(`"other", *`, `"abc"`) {
			t.Fatal("wildcard combined with tag list must not match")
		}
		if !ifNoneMatchHeaderMatches([]string{`"x"`, `W/"abc"`}, `"abc"`) {
			t.Fatal("expected weak ETag match across header slice")
		}
		if ifNoneMatchHeaderMatches([]string{`*`}, "") {
			t.Fatal("empty ETag must never match")
		}
	})
}

func TestServerHardenR264RateLimiterEvictClientIPAndAuthPrecedence(t *testing.T) {
	t.Parallel()

	t.Run("evictLocked respects exact stale cutoff boundary and LRU cap", func(t *testing.T) {
		now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		lim := newIPRateLimiterWithCap(2, time.Minute, 3)
		lim.staleTTL = 10 * time.Minute
		lim.nowFn = func() time.Time { return now }

		if !lim.Allow("192.0.2.1") {
			t.Fatal("expected allow for 192.0.2.1")
		}
		now = now.Add(time.Nanosecond)
		if !lim.Allow("192.0.2.2") {
			t.Fatal("expected allow for 192.0.2.2")
		}
		now = now.Add(lim.staleTTL)
		// 192.0.2.1 is strictly before cutoff (now-staleTTL); 192.0.2.2 is at exact cutoff.
		if !lim.Allow("192.0.2.3") {
			t.Fatal("expected allow for 192.0.2.3")
		}
		lim.mu.Lock()
		_, has1 := lim.buckets["192.0.2.1"]
		_, has2 := lim.buckets["192.0.2.2"]
		lim.mu.Unlock()
		if has1 {
			t.Fatal("expected stale bucket 192.0.2.1 to be evicted")
		}
		if !has2 {
			t.Fatal("expected exact-cutoff bucket 192.0.2.2 to remain")
		}
	})

	t.Run("clientIP skips empty trailing XFF header lines and ignores untrusted proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:4444"
		req.Header.Add("X-Forwarded-For", "198.51.100.42, 100.64.0.10")
		req.Header.Add("X-Forwarded-For", "   ")
		if got := clientIP(req); got != "198.51.100.42" {
			t.Fatalf("clientIP=%q, want 198.51.100.42", got)
		}

		untrusted := httptest.NewRequest(http.MethodGet, "/", nil)
		untrusted.RemoteAddr = "203.0.113.9:5555"
		untrusted.Header.Set("X-Forwarded-For", "198.51.100.42")
		if got := clientIP(untrusted); got != "203.0.113.9" {
			t.Fatalf("untrusted clientIP=%q, want 203.0.113.9", got)
		}

		empty := httptest.NewRequest(http.MethodGet, "/", nil)
		empty.RemoteAddr = ""
		if got := clientIP(empty); got != "unknown" {
			t.Fatalf("empty clientIP=%q, want unknown", got)
		}
	})

	t.Run("authenticateHostRequest whitespace bearer and precedence", func(t *testing.T) {
		signer, err := auth.NewSigner("r264-auth-precedence-secret-key!")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hostTok := signer.SignHost("AB23CD")
		playerTok := signer.SignPlayer("AB23CD", "pid-1")
		otherRoomHost := signer.SignHost("ZZ99YY")

		req1 := httptest.NewRequest(http.MethodGet, "/", nil)
		req1.Header.Set("Authorization", "Bearer    ")
		req1.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		if st, ok := authenticateHostRequest(req1, signer, "AB23CD"); ok || st != http.StatusForbidden {
			t.Fatalf("whitespace bearer + player cookie: (%d,%v), want (403,false)", st, ok)
		}

		req2 := httptest.NewRequest(http.MethodGet, "/", nil)
		req2.Header.Set("Authorization", "Bearer "+hostTok)
		req2.AddCookie(&http.Cookie{Name: auth.HostCookieName, Value: "invalid"})
		if st, ok := authenticateHostRequest(req2, signer, "AB23CD"); !ok || st != http.StatusOK {
			t.Fatalf("valid bearer + invalid cookie: (%d,%v), want (200,true)", st, ok)
		}

		req3 := httptest.NewRequest(http.MethodGet, "/", nil)
		req3.Header.Set("Authorization", "Bearer "+otherRoomHost)
		if st, ok := authenticateHostRequest(req3, signer, "AB23CD"); ok || st != http.StatusUnauthorized {
			t.Fatalf("cross-room host token: (%d,%v), want (401,false)", st, ok)
		}
	})

	t.Run("concurrent limiter clientIP export and room creation race", func(t *testing.T) {
		signer, err := auth.NewSigner("r264-concurrent-race-secret-key!")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hub := game.NewHub(5*time.Minute, time.Minute)
		t.Cleanup(func() { hub.Close() })
		room, err := hub.CreateRoom(sheets.DemoQuiz())
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}
		hostTok := signer.SignHost(room.Code)
		lim := newIPRateLimiterWithCap(5, time.Minute, 16)
		expHandler := handleExportRoomCSV(hub, signer)

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				msgLim := newWSMsgRateLimiter(false)
				for j := 0; j < 20; j++ {
					ip := "198.51.100." + strings.TrimSpace(path.Base("/"+string(rune('1'+(id+j)%8))))
					_ = lim.Allow(ip)
					_ = msgLim.allow()
					r := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
					r.RemoteAddr = "127.0.0.1:1234"
					r.Header.Add("X-Forwarded-For", "203.0.113.10")
					r.Header.Add("X-Forwarded-For", " ")
					_ = clientIP(r)
					r.SetPathValue("code", room.Code)
					r.Header.Set("Authorization", "Bearer "+hostTok)
					rec := httptest.NewRecorder()
					expHandler.ServeHTTP(rec, r)
				}
			}(i)
		}
		wg.Wait()
	})
}

func TestServerHardenR264WSPingDefaultFallbacks(t *testing.T) {
	origInterval, origTimeout := wsPingInterval, wsPingTimeout
	wsPingInterval = 0
	wsPingTimeout = -1 * time.Second
	t.Cleanup(func() {
		wsPingInterval = origInterval
		wsPingTimeout = origTimeout
	})

	signer, err := auth.NewSigner("r264-ws-ping-fallback-secret-key")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(5*time.Minute, time.Minute)
	t.Cleanup(func() { hub.Close() })
	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}
	hostTok := signer.SignHost(room.Code)
	limit := int32(4)
	tracker := &wsConnTracker{limit: &limit}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", handleWS(hub, signer, []string{"127.0.0.1:*"}, tracker))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws?room=" + room.Code + "&token=" + url.QueryEscape(hostTok)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("websocket.Dial: %v", err)
	}
	// Stop room cleanly and verify handler exits without panic or leak.
	room.Stop()
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	deadline := time.Now().Add(2 * time.Second)
	for tracker.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := tracker.active.Load(); got != 0 {
		t.Fatalf("tracker.active=%d after close, want 0", got)
	}
}
