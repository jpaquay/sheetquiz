package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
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

func r251SignIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, kid, aud, email string, now time.Time) string {
	t.Helper()
	hb, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	cb, _ := json.Marshal(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   aud,
		"email": email,
		"sub":   "sub-r251",
		"iat":   now.Add(-time.Minute).Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign iap jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r251NewIAPVerifier(t *testing.T, aud string, allowed []string) (*auth.IAPVerifier, *ecdsa.PrivateKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	xBuf := make([]byte, 32)
	yBuf := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBuf)
	priv.PublicKey.Y.FillBytes(yBuf)
	jwks, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kid": "k251", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
			"x": base64.RawURLEncoding.EncodeToString(xBuf),
			"y": base64.RawURLEncoding.EncodeToString(yBuf),
		}},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwks)
	}))
	t.Cleanup(srv.Close)
	v := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    aud,
		AdminEmails: auth.ParseAdminEmails(strings.Join(allowed, ",")),
		JWKURL:      srv.URL,
	})
	return v, priv
}

func TestServerHardenR251StaticHelpersRewriteAndAuthMe(t *testing.T) {
	t.Run("rewriteAssetURLs contentTypeForPath and ifNoneMatchHeaderMatches", func(t *testing.T) {
		html := `<script src="./app.js"></script><link href="./style.css"><img src="https://cdn.example.test/x.png"><script src="./unhashed.js"></script>`
		got := rewriteAssetURLs(html, map[string]string{"app.js": "abc123", "style.css": ""})
		if !strings.Contains(got, `src="./app.js?v=abc123"`) {
			t.Fatalf("expected hashed app.js rewrite, got %s", got)
		}
		if strings.Contains(got, `style.css?v=`) || strings.Contains(got, `unhashed.js?v=`) {
			t.Fatalf("unexpected rewrite for empty/missing hash: %s", got)
		}

		if ct := contentTypeForPath("bundle.mjs", nil); ct != "text/javascript; charset=utf-8" {
			t.Fatalf("expected mjs content type, got %q", ct)
		}
		if ct := contentTypeForPath("blob.unknownext251", []byte("plain text bytes")); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("expected sniffed text/plain fallback, got %q", ct)
		}
		if ifNoneMatchHeaderMatches([]string{`"abc"`}, "") {
			t.Fatal("empty etag must never match")
		}
		if !ifNoneMatchHeaderMatches([]string{`"other"`, `W/"abc"`}, `"abc"`) {
			t.Fatal("weak etag in second header value should match")
		}
		if !ifNoneMatchHeaderMatches([]string{"*"}, `"abc"`) {
			t.Fatal("wildcard etag should match")
		}
	})

	t.Run("handleAuthMe states under concurrent race", func(t *testing.T) {
		aud := "/projects/1/apps/r251"
		iap, priv := r251NewIAPVerifier(t, aud, []string{"admin@example.test"})
		now := time.Now().UTC()
		unauthJWT := r251SignIAPJWT(t, priv, "k251", aud, "guest@example.test", now)
		adminJWT := r251SignIAPJWT(t, priv, "k251", aud, "admin@example.test", now)
		picker := pickerConfig{ClientID: "cid-251", APIKey: "key-251", AppID: "app-251"}

		handler := handleAuthMe(iap, nil, picker, "https://host.example.test")
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
				req.Header.Set(auth.IAPAssertionHeader, unauthJWT)
				rec := httptest.NewRecorder()
				handler(rec, req)
				if rec.Code != http.StatusOK {
					t.Errorf("unauth status = %d", rec.Code)
					return
				}
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Errorf("decode unauth body: %v", err)
					return
				}
				if body["authenticated"] != true || body["email"] != "guest@example.test" || body["is_admin"] != false || body["picker_configured"] != false {
					t.Errorf("unexpected unauth payload: %+v", body)
				}
			}()
			go func() {
				defer wg.Done()
				req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
				req.Header.Set(auth.IAPAssertionHeader, adminJWT)
				rec := httptest.NewRecorder()
				handler(rec, req)
				var body map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Errorf("decode admin body: %v", err)
					return
				}
				if body["authenticated"] != true || body["is_admin"] != true || body["picker_configured"] != true {
					t.Errorf("unexpected admin payload: %+v", body)
				}
			}()
		}
		wg.Wait()

		openHandler := handleAuthMe(nil, nil, picker, "https://host.example.test")
		rec := httptest.NewRecorder()
		openHandler(rec, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
		var openBody map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &openBody); err != nil {
			t.Fatalf("decode open body: %v", err)
		}
		if openBody["iap_required"] != false || openBody["is_admin"] != true || openBody["picker_configured"] != true {
			t.Fatalf("unexpected open payload: %+v", openBody)
		}
	})
}

func TestServerHardenR251HostProxyCreateRoomAndCSVEdges(t *testing.T) {
	t.Run("newHostProxyHandlerWithTransport strips spoofed headers and clones TLS config", func(t *testing.T) {
		target, err := url.Parse("https://upstream.example.test")
		if err != nil {
			t.Fatalf("parse target: %v", err)
		}
		origTLS := &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
		base := &http.Transport{TLSClientConfig: origTLS}
		_ = newHostProxyHandlerWithTransport(target, nil, []byte("r251-secret"), base)
		if len(origTLS.NextProtos) != 2 || origTLS.NextProtos[0] != "h2" {
			t.Fatalf("caller TLSClientConfig was mutated: %+v", origTLS.NextProtos)
		}

		aud := "/projects/1/apps/proxy251"
		iap, priv := r251NewIAPVerifier(t, aud, []string{"admin@example.test"})
		unauthJWT := r251SignIAPJWT(t, priv, "k251", aud, "guest@example.test", time.Now().UTC())
		proxyH := newHostProxyHandlerWithTransport(target, iap, []byte("r251-secret"), nil)
		req := httptest.NewRequest(http.MethodGet, "https://host.example.test/api/rooms", nil)
		req.Header.Set(auth.IAPAssertionHeader, unauthJWT)
		req.Header.Set("X-SheetQuiz-Spoof", "1")
		rec := httptest.NewRecorder()
		proxyH.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for unauthorized IAP on proxy, got %d", rec.Code)
		}
	})

	t.Run("handleCreateRoom IAP gate multipart limits and CSV metadata synthesis", func(t *testing.T) {
		aud := "/projects/1/apps/create251"
		iap, priv := r251NewIAPVerifier(t, aud, []string{"admin@example.test"})
		signer, err := auth.NewSigner("r251-server-secret")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hub := game.NewHub(time.Minute, time.Minute)
		h := handleCreateRoom(hub, signer, iap, nil, pickerConfig{}, "https://quiz.example.test")

		// Missing IAP JWT => 401.
		reqNoIAP := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
		reqNoIAP.Header.Set("Content-Type", "application/json")
		recNoIAP := httptest.NewRecorder()
		h(recNoIAP, reqNoIAP)
		if recNoIAP.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 without IAP, got %d", recNoIAP.Code)
		}

		// Unauthorized IAP email => 403.
		guestJWT := r251SignIAPJWT(t, priv, "k251", aud, "guest@example.test", time.Now().UTC())
		reqGuest := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(`{"demo":true}`))
		reqGuest.Header.Set("Content-Type", "application/json")
		reqGuest.Header.Set(auth.IAPAssertionHeader, guestJWT)
		recGuest := httptest.NewRecorder()
		h(recGuest, reqGuest)
		if recGuest.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for guest IAP, got %d", recGuest.Code)
		}

		adminJWT := r251SignIAPJWT(t, priv, "k251", aud, "admin@example.test", time.Now().UTC())

		// Oversized sheet_url => 400.
		bigURLBody, _ := json.Marshal(map[string]any{"sheet_url": "https://example.test/" + strings.Repeat("a", maxSheetURLLen)})
		reqBigURL := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(bigURLBody))
		reqBigURL.Header.Set("Content-Type", "application/json")
		reqBigURL.Header.Set(auth.IAPAssertionHeader, adminJWT)
		recBigURL := httptest.NewRecorder()
		h(recBigURL, reqBigURL)
		if recBigURL.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for oversized sheet_url, got %d", recBigURL.Code)
		}

		// Unsafe picker token => 401.
		badTokBody, _ := json.Marshal(map[string]any{"demo": true, "google_access_token": "tok\r\ninject"})
		reqBadTok := httptest.NewRequest(http.MethodPost, "/api/rooms", bytes.NewReader(badTokBody))
		reqBadTok.Header.Set("Content-Type", "application/json")
		reqBadTok.Header.Set(auth.IAPAssertionHeader, adminJWT)
		recBadTok := httptest.NewRecorder()
		h(recBadTok, reqBadTok)
		if recBadTok.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for unsafe picker token, got %d", recBadTok.Code)
		}

		// Oversized multipart file part => 413.
		var mpFile bytes.Buffer
		mw := multipart.NewWriter(&mpFile)
		fw, err := mw.CreateFormFile("questions", "q.csv")
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		_, _ = fw.Write(bytes.Repeat([]byte("a"), sheets.MaxCSVBytes+1))
		_ = mw.Close()
		reqBigFile := httptest.NewRequest(http.MethodPost, "/api/rooms", &mpFile)
		reqBigFile.Header.Set("Content-Type", mw.FormDataContentType())
		reqBigFile.Header.Set(auth.IAPAssertionHeader, adminJWT)
		recBigFile := httptest.NewRecorder()
		h(recBigFile, reqBigFile)
		if recBigFile.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for oversized multipart file, got %d body=%s", recBigFile.Code, recBigFile.Body.String())
		}

		// Oversized multipart form field value => 413.
		var mpVal bytes.Buffer
		mw2 := multipart.NewWriter(&mpVal)
		_ = mw2.WriteField("questions_csv", strings.Repeat("b", sheets.MaxCSVBytes+1))
		_ = mw2.Close()
		reqBigVal := httptest.NewRequest(http.MethodPost, "/api/rooms", &mpVal)
		reqBigVal.Header.Set("Content-Type", mw2.FormDataContentType())
		reqBigVal.Header.Set(auth.IAPAssertionHeader, adminJWT)
		recBigVal := httptest.NewRecorder()
		h(recBigVal, reqBigVal)
		if recBigVal.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 for oversized multipart value, got %d body=%s", recBigVal.Code, recBigVal.Body.String())
		}

		// Non-integer default_time_sec in multipart => 422.
		var mpBadTime bytes.Buffer
		mw3 := multipart.NewWriter(&mpBadTime)
		_ = mw3.WriteField("questions_csv", "question,type,correct,option_a,option_b\nQ?,mcq,A,Yes,No\n")
		_ = mw3.WriteField("default_time_sec", "abc")
		_ = mw3.Close()
		reqBadTime := httptest.NewRequest(http.MethodPost, "/api/rooms", &mpBadTime)
		reqBadTime.Header.Set("Content-Type", mw3.FormDataContentType())
		reqBadTime.Header.Set(auth.IAPAssertionHeader, adminJWT)
		recBadTime := httptest.NewRecorder()
		h(recBadTime, reqBadTime)
		if recBadTime.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 for non-integer default_time_sec, got %d body=%s", recBadTime.Code, recBadTime.Body.String())
		}

		// Valid synthesizeMetaCSV round-trip + empty input.
		if empty, err := synthesizeMetaCSV("  ", "", 0); err != nil || empty != "" {
			t.Fatalf("expected empty synthesized meta CSV, got %q err=%v", empty, err)
		}
		metaCSV, err := synthesizeMetaCSV("Quiz Title", "classic", 25)
		if err != nil || !strings.Contains(metaCSV, "Quiz Title,25,classic") {
			t.Fatalf("unexpected synthesized meta CSV: %q err=%v", metaCSV, err)
		}
	})

	t.Run("authenticateHostRequest precedence and handleExportRoomCSV closed room", func(t *testing.T) {
		signer, err := auth.NewSigner("r251-export-secret")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		hub := game.NewHub(time.Minute, time.Minute)
		room, err := hub.CreateRoom(sheets.DemoQuizForLang("en"))
		if err != nil {
			t.Fatalf("CreateRoom: %v", err)
		}

		hostTok := signer.SignHost(room.Code)
		playerTok := signer.SignPlayer(room.Code, "p1")

		// Bearer host wins even when player cookie is also present.
		reqBoth := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
		reqBoth.Header.Set("Authorization", "Bearer "+hostTok)
		reqBoth.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		if status, ok := authenticateHostRequest(reqBoth, signer, room.Code); !ok || status != http.StatusOK {
			t.Fatalf("expected host bearer auth to win, got status=%d ok=%v", status, ok)
		}

		// Player-only cookie yields 403.
		reqPlayer := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
		reqPlayer.Header.Set("Authorization", "Bearer   ")
		reqPlayer.AddCookie(&http.Cookie{Name: auth.PlayerCookieName, Value: playerTok})
		if status, ok := authenticateHostRequest(reqPlayer, signer, room.Code); ok || status != http.StatusForbidden {
			t.Fatalf("expected 403 for player-only auth, got status=%d ok=%v", status, ok)
		}

		// Stop the room and ensure export returns 410 Gone.
		room.Stop()
		select {
		case <-room.Done():
		case <-time.After(time.Second):
			t.Fatal("room did not stop in time")
		}
		reqExport := httptest.NewRequest(http.MethodGet, "/api/rooms/"+room.Code+"/export.csv", nil)
		reqExport.SetPathValue("code", room.Code)
		reqExport.Header.Set("Authorization", "Bearer "+hostTok)
		recExport := httptest.NewRecorder()
		handleExportRoomCSV(hub, signer)(recExport, reqExport)
		if recExport.Code != http.StatusGone {
			t.Fatalf("expected 410 Gone for closed room export, got %d body=%s", recExport.Code, recExport.Body.String())
		}

		// Verify sanitizeCSVCell neutralizes formula prefixes.
		for _, in := range []string{"=SUM(A1)", "+1+2", "-1+2", "@CMD", "\tcmd", "\rcmd"} {
			if out := sanitizeCSVCell(in); !strings.HasPrefix(out, "'") {
				t.Errorf("sanitizeCSVCell(%q) = %q, expected leading apostrophe", in, out)
			}
		}
		if code := sanitizeFilenameCode("AB-12/../../x"); strings.ContainsAny(code, "/.\\") {
			t.Fatalf("sanitizeFilenameCode left unsafe chars: %q", code)
		}
	})
}

func TestServerHardenR251WSMsgLimiterOriginAndRateLimiterConcurrency(t *testing.T) {
	t.Run("wsMsgRateLimiter nil nowFn and decodeWSInbound", func(t *testing.T) {
		lim := &wsMsgRateLimiter{burst: 2, ratePerS: 1, tokens: 2, lastSeen: time.Now()}
		if !lim.allow() || !lim.allow() || lim.allow() {
			t.Fatal("expected burst=2 allow/allow/deny with nil nowFn")
		}
		if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":1}`)); ok {
			t.Fatal("PLAYER_ANSWER without question_index must be rejected")
		}
		msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2}`))
		if !ok || msg.QuestionIndex != 2 || msg.Choice != -1 {
			t.Fatalf("unexpected decoded PLAYER_ANSWER: msg=%+v ok=%v", msg, ok)
		}
	})

	t.Run("isAllowedWSOrigin and isTrustedOriginHost edges", func(t *testing.T) {
		reqDup := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/ws", nil)
		reqDup.Header.Add("Origin", "https://quiz.example.test")
		reqDup.Header.Add("Origin", "https://other.example.test")
		if isAllowedWSOrigin(reqDup, nil) {
			t.Fatal("duplicate Origin headers must be rejected")
		}

		reqDowngrade := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/ws", nil)
		reqDowngrade.RemoteAddr = "10.0.0.2:443"
		reqDowngrade.Header.Set("X-Forwarded-Proto", "https")
		reqDowngrade.Header.Set("Origin", "http://quiz.example.test")
		if isAllowedWSOrigin(reqDowngrade, nil) {
			t.Fatal("https request must reject http origin")
		}
		if isTrustedOriginHost(reqDowngrade, "http://quiz.example.test", []string{"quiz.example.test"}) {
			t.Fatal("https request must reject http origin in CSRF guard")
		}

		reqProxy := httptest.NewRequest(http.MethodPost, "https://internal.example.test/api", nil)
		reqProxy.RemoteAddr = "10.0.0.2:8080"
		reqProxy.Header.Set("X-Forwarded-Host", "public.example.test")
		if !isTrustedOriginHost(reqProxy, "https://public.example.test", nil) {
			t.Fatal("expected single X-Forwarded-Host from trusted proxy to be trusted")
		}
		reqProxy.Header.Set("X-Forwarded-Host", "public.example.test, evil.example.test")
		if isTrustedOriginHost(reqProxy, "https://public.example.test", nil) {
			t.Fatal("comma-separated X-Forwarded-Host must not be trusted")
		}
		reqProxy.RemoteAddr = "203.0.113.9:8080"
		reqProxy.Header.Set("X-Forwarded-Host", "public.example.test")
		if isTrustedOriginHost(reqProxy, "https://public.example.test", nil) {
			t.Fatal("untrusted remote addr must ignore X-Forwarded-Host")
		}
	})

	t.Run("ipRateLimiter eviction cap race and clientIP edges", func(t *testing.T) {
		lim := newIPRateLimiterWithCap(2, time.Second, 4)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 25; j++ {
					ip := "203.0.113." + string(rune('1'+(id*7+j)%9))
					_ = lim.Allow(ip)
				}
			}(i)
		}
		wg.Wait()
		lim.mu.Lock()
		n := len(lim.buckets)
		lim.mu.Unlock()
		if n > 4 {
			t.Fatalf("rate limiter exceeded maxBuckets cap: got %d > 4", n)
		}

		if got := clientIP(nil); got != "unknown" {
			t.Fatalf("nil request clientIP = %q, want unknown", got)
		}
		emptyReq := httptest.NewRequest(http.MethodGet, "/", nil)
		emptyReq.RemoteAddr = "   "
		if got := clientIP(emptyReq); got != "unknown" {
			t.Fatalf("empty RemoteAddr clientIP = %q, want unknown", got)
		}
		bareReq := httptest.NewRequest(http.MethodGet, "/", nil)
		bareReq.RemoteAddr = "203.0.113.42"
		if got := clientIP(bareReq); got != "203.0.113.42" {
			t.Fatalf("bare IP clientIP = %q, want 203.0.113.42", got)
		}
		xffReq := httptest.NewRequest(http.MethodGet, "/", nil)
		xffReq.RemoteAddr = "10.0.0.5:8080"
		xffReq.Header.Add("X-Forwarded-For", "198.51.100.7, not-an-ip")
		xffReq.Header.Add("X-Forwarded-For", "100.64.0.9, 10.0.0.1")
		if got := clientIP(xffReq); got != "198.51.100.7" {
			t.Fatalf("multi-header XFF clientIP = %q, want 198.51.100.7", got)
		}
	})
}
