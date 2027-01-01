package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/jpaquay/sheetquiz/internal/voice"
)

func signIAPAssertion(t *testing.T, priv *ecdsa.PrivateKey, kid, aud, email string) string {
	t.Helper()
	now := time.Now().UTC().Unix()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT", "kid": kid})
	payBytes, _ := json.Marshal(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   aud,
		"sub":   "accounts.google.com:123",
		"email": email,
		"iat":   now - 10,
		"exp":   now + 300,
	})
	input := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestHostProxyHTTPAndWebSocket(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	// Mock upstream sheetquiz server handling both HTTP and WebSocket upgrades.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close(websocket.StatusNormalClosure, "")
			_, msg, err := c.Read(r.Context())
			if err == nil {
				_ = c.Write(r.Context(), websocket.MessageText, append([]byte("echo:"), msg...))
			}
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"iap":        r.Header.Get(auth.IAPAssertionHeader),
			"proxy_iap":  r.Header.Get(auth.ProxyIAPAssertionHeader),
			"proxy_auth": r.Header.Get(auth.ProxyAuthHeader),
			"spoof":      r.Header.Get("X-SheetQuiz-Spoof"),
			"proto":      r.Header.Get("X-Forwarded-Proto"),
			"host":       r.Header.Get("X-Forwarded-Host"),
		})
	}))
	defer upstream.Close()

	targetURL, _ := url.Parse(upstream.URL)
	proxySecret := []byte("shared-proxy-secret-32-bytes-len")
	adminEmails := auth.ParseAdminEmails("host@example.com,admin@example.com")
	iap := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    "123456789012-client.apps.googleusercontent.com",
		AdminEmails: adminEmails,
		JWKURL:      jwkSrv.URL,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealth)
	mux.Handle("/", newHostProxyHandler(targetURL, iap, proxySecret))
	proxySrv := httptest.NewServer(mux)
	defer proxySrv.Close()

	// Health check bypasses IAP.
	hResp, err := http.Get(proxySrv.URL + "/healthz")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status=%v err=%v", hResp, err)
	}
	_ = hResp.Body.Close()

	// Unauthenticated root request must return 401.
	unauthResp, err := http.Get(proxySrv.URL + "/")
	if err != nil {
		t.Fatalf("unauth GET: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", unauthResp.StatusCode)
	}

	// Inbound X-SheetQuiz-* headers alone (without X-Goog-IAP-JWT-Assertion) must be stripped & fail 401.
	spoofReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/api/auth/me", nil)
	spoofJWT := signIAPAssertion(t, priv, "k1", "123456789012-client.apps.googleusercontent.com", "host@example.com")
	spoofReq.Header.Set(auth.ProxyIAPAssertionHeader, spoofJWT)
	spoofReq.Header.Set(auth.ProxyAuthHeader, auth.SignProxyAssertion(proxySecret, spoofJWT, time.Now().UTC()))
	spoofResp, err := http.DefaultClient.Do(spoofReq)
	if err != nil {
		t.Fatalf("spoof GET: %v", err)
	}
	_ = spoofResp.Body.Close()
	if spoofResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("spoof status = %d, want 401", spoofResp.StatusCode)
	}

	// Authorized IAP user gets proxied with X-SheetQuiz-IAP-Assertion & X-SheetQuiz-Proxy-Auth, and untrusted X-SheetQuiz-Spoof stripped.
	jwt := signIAPAssertion(t, priv, "k1", "123456789012-client.apps.googleusercontent.com", "host@example.com")
	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/api/auth/me", nil)
	req.Header.Set(auth.IAPAssertionHeader, jwt)
	req.Header.Set("X-SheetQuiz-Spoof", "evil")
	req.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("authed GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authed status = %d, want 200", resp.StatusCode)
	}
	raw, _ := io.ReadAll(resp.Body)
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("decode proxy resp: %v", err)
	}
	if got["iap"] != jwt || got["proto"] != "https" || got["proxy_iap"] != jwt || got["spoof"] != "" {
		t.Fatalf("unexpected proxied headers: %+v", got)
	}
	if !auth.VerifyProxyAssertion(proxySecret, jwt, got["proxy_auth"], time.Now().UTC()) {
		t.Fatalf("expected valid X-SheetQuiz-Proxy-Auth, got %q", got["proxy_auth"])
	}

	// WebSocket upgrade proxies cleanly when IAP JWT is valid.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/ws"
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{auth.IAPAssertionHeader: []string{jwt}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial through proxy failed: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "")
	if err := wsConn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, echo, err := wsConn.Read(ctx)
	if err != nil || string(echo) != "echo:ping" {
		t.Fatalf("ws read = %q err=%v, want echo:ping", string(echo), err)
	}
}

func TestHostProxyTLSHTTP2Upstream(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	// Upstream supports HTTP/2 over TLS (mirroring Cloud Run / Google Frontend).
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.Close(websocket.StatusNormalClosure, "")
			_, msg, err := c.Read(r.Context())
			if err == nil {
				_ = c.Write(r.Context(), websocket.MessageText, append([]byte("tls-echo:"), msg...))
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok:" + r.Proto))
	}))
	upstream.EnableHTTP2 = true
	upstream.StartTLS()
	defer upstream.Close()

	targetURL, _ := url.Parse(upstream.URL)
	iap := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    "123456789012-client.apps.googleusercontent.com",
		AdminEmails: auth.ParseAdminEmails("host@example.com,admin@example.com"),
		JWKURL:      jwkSrv.URL,
	})
	baseTr := upstream.Client().Transport.(*http.Transport)
	proxySrv := httptest.NewServer(newHostProxyHandlerWithTransport(targetURL, iap, []byte("secret-key"), baseTr))
	defer proxySrv.Close()

	jwt := signIAPAssertion(t, priv, "k1", "123456789012-client.apps.googleusercontent.com", "admin@example.com")
	req, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/host", nil)
	req.Header.Set(auth.IAPAssertionHeader, jwt)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("TLS upstream GET: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok:HTTP/1.1" {
		t.Fatalf("status=%d body=%q, want 200 ok:HTTP/1.1", resp.StatusCode, string(body))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/ws"
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{auth.IAPAssertionHeader: []string{jwt}},
	})
	if err != nil {
		t.Fatalf("websocket.Dial through TLS HTTP/2-capable proxy failed: %v", err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "")
	if err := wsConn.Write(ctx, websocket.MessageText, []byte("ping")); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_, echo, err := wsConn.Read(ctx)
	if err != nil || string(echo) != "tls-echo:ping" {
		t.Fatalf("ws read = %q err=%v, want tls-echo:ping", string(echo), err)
	}
}

func TestEndToEndProxyWithGFEStrippingAndWSOrigins(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "gfe-k1",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	signer, err := auth.NewSigner("shared-cloud-run-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	origins := allowedOriginPatterns("https://quiz.example.com", "https://host.quiz.example.com", "")
	adminEmails := auth.ParseAdminEmails("host@example.com,admin@example.com")

	upstreamIAP := auth.NewIAPVerifier(auth.IAPConfig{
		Required:          true,
		Audience:          "/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		AdminEmails:       adminEmails,
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: signer.KeyMaterial(),
	})

	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	voiceSvc := voice.NewService(voice.Config{
		APIKey:                "test-gemini-key",
		AllowedOriginPatterns: origins,
	})
	upstreamMux := http.NewServeMux()
	upstreamMux.HandleFunc("GET /healthz", handleHealth)
	upstreamHandler := buildAppHandler(
		upstreamMux,
		hub,
		signer,
		upstreamIAP,
		nil,
		voiceSvc,
		"https://quiz.example.com",
		"https://host.quiz.example.com",
		origins,
		"",
		"",
	)

	// Wrap upstreamHandler to simulate Google Frontend (GFE) stripping X-Goog-IAP-JWT-Assertion
	// on incoming requests to the non-IAP public Cloud Run service.
	gfeStrippedUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del(auth.IAPAssertionHeader)
		upstreamHandler.ServeHTTP(w, r)
	}))
	defer gfeStrippedUpstream.Close()

	targetURL, _ := url.Parse(gfeStrippedUpstream.URL)
	proxyIAP := auth.NewIAPVerifier(auth.IAPConfig{
		Required:    true,
		Audience:    "/projects/123456789012/locations/europe-west1/services/sheetquiz-host",
		AdminEmails: adminEmails,
		JWKURL:      jwkSrv.URL,
	})
	proxySrv := httptest.NewServer(newHostProxyHandler(targetURL, proxyIAP, signer.KeyMaterial()))
	defer proxySrv.Close()

	// 1. Direct unauthenticated POST /api/rooms on upstream -> 401.
	resp, err := http.Post(gfeStrippedUpstream.URL+"/api/rooms", "application/json", strings.NewReader(`{"demo":true}`))
	if err != nil {
		t.Fatalf("direct POST /api/rooms: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("direct unauth POST /api/rooms = %d, want 401", resp.StatusCode)
	}

	// 2. Spoofed X-SheetQuiz-IAP-Assertion with invalid X-SheetQuiz-Proxy-Auth on upstream -> 401.
	validJWT := signIAPAssertion(t, priv, "gfe-k1", "/projects/123456789012/locations/europe-west1/services/sheetquiz-host", "admin@example.com")
	spoofReq, _ := http.NewRequest(http.MethodPost, gfeStrippedUpstream.URL+"/api/rooms", strings.NewReader(`{"demo":true}`))
	spoofReq.Header.Set("Content-Type", "application/json")
	spoofReq.Header.Set(auth.ProxyIAPAssertionHeader, validJWT)
	spoofReq.Header.Set(auth.ProxyAuthHeader, fmt.Sprintf("%d.deadbeef", time.Now().UTC().Unix()))
	spoofResp, err := http.DefaultClient.Do(spoofReq)
	if err != nil {
		t.Fatalf("spoofed POST /api/rooms: %v", err)
	}
	_ = spoofResp.Body.Close()
	if spoofResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("spoofed proxy headers POST /api/rooms = %d, want 401", spoofResp.StatusCode)
	}

	// 3. Proxied GET /api/auth/me via sheetquiz-host (with GFE stripping X-Goog-IAP-JWT-Assertion) -> 200 is_admin:true.
	meReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/api/auth/me", nil)
	meReq.Header.Set(auth.IAPAssertionHeader, validJWT)
	meReq.Header.Set("X-Forwarded-Proto", "https")
	meResp, err := http.DefaultClient.Do(meReq)
	if err != nil {
		t.Fatalf("proxied /api/auth/me: %v", err)
	}
	var meBody struct {
		IAPRequired   bool   `json:"iap_required"`
		Authenticated bool   `json:"authenticated"`
		IsAdmin       bool   `json:"is_admin"`
		Email         string `json:"email"`
	}
	_ = json.NewDecoder(meResp.Body).Decode(&meBody)
	_ = meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK || !meBody.Authenticated || !meBody.IsAdmin || meBody.Email != "admin@example.com" {
		t.Fatalf("unexpected /api/auth/me: status=%d body=%+v", meResp.StatusCode, meBody)
	}

	// 4. Proxied POST /api/rooms {demo:true, lang:"fr"} -> 201 with room_code & host_token.
	createReq, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/api/rooms", strings.NewReader(`{"demo":true,"lang":"fr"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set(auth.IAPAssertionHeader, validJWT)
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatalf("proxied POST /api/rooms: %v", err)
	}
	var roomResp struct {
		RoomCode  string `json:"room_code"`
		HostToken string `json:"host_token"`
	}
	_ = json.NewDecoder(createResp.Body).Decode(&roomResp)
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated || roomResp.RoomCode == "" || roomResp.HostToken == "" {
		t.Fatalf("proxied create room failed: status=%d body=%+v", createResp.StatusCode, roomResp)
	}

	// 5. Proxied WebSocket /ws with Origin: https://host.quiz.example.com -> succeeds!
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/ws?room=" + url.QueryEscape(roomResp.RoomCode) + "&token=" + url.QueryEscape(roomResp.HostToken)
	wsConn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			auth.IAPAssertionHeader: []string{validJWT},
			"Origin":                []string{"https://host.quiz.example.com"},
		},
	})
	if err != nil {
		t.Fatalf("proxied /ws with Origin https://host.quiz.example.com failed: %v", err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "")

	// 6. Proxied WebSocket /ws/voice with Origin: https://host.quiz.example.com -> succeeds!
	voiceWSURL := "ws" + strings.TrimPrefix(proxySrv.URL, "http") + "/ws/voice?room=" + url.QueryEscape(roomResp.RoomCode) + "&token=" + url.QueryEscape(roomResp.HostToken)
	voiceConn, _, err := websocket.Dial(ctx, voiceWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			auth.IAPAssertionHeader: []string{validJWT},
			"Origin":                []string{"https://host.quiz.example.com"},
		},
	})
	if err != nil {
		t.Fatalf("proxied /ws/voice with Origin https://host.quiz.example.com failed: %v", err)
	}
	_ = voiceConn.Close(websocket.StatusNormalClosure, "")

	// 7. Disallowed Origin on /ws must be rejected with HTTP 403.
	evilWSURL := "ws" + strings.TrimPrefix(gfeStrippedUpstream.URL, "http") + "/ws?room=" + url.QueryEscape(roomResp.RoomCode) + "&token=" + url.QueryEscape(roomResp.HostToken)
	evilConn, evilResp, err := websocket.Dial(ctx, evilWSURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Origin": []string{"https://evil.example.com"},
		},
	})
	if err == nil {
		_ = evilConn.Close(websocket.StatusNormalClosure, "")
		t.Fatal("expected /ws with untrusted Origin https://evil.example.com to fail")
	}
	if evilResp == nil || evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("evil origin status = %v, want 403", evilResp)
	}
}

func TestSecurityHeadersCacheControlGzipAndRateLimit(t *testing.T) {
	signer, err := auth.NewSigner("middleware-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()

	room, err := hub.CreateRoom(sheets.DemoQuiz())
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	origins := allowedOriginPatterns("https://quiz.example.com", "https://host.quiz.example.com", "")
	mux := http.NewServeMux()
	app := buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "https://host.quiz.example.com", origins, "", "")
	srv := httptest.NewServer(app)
	defer srv.Close()

	// Security headers + Cache-Control: no-store + gzip on /api/auth/me (with HTTPS X-Forwarded-Proto).
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/auth/me", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Accept-Encoding", "gzip")
	// Disable Transport auto-decompression so we can inspect raw Content-Encoding: gzip.
	rawClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}
	resp, err := rawClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/auth/me: %v", err)
	}
	rawBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff: %q", resp.Header.Get("X-Content-Type-Options"))
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing X-Frame-Options: %q", resp.Header.Get("X-Frame-Options"))
	}
	if resp.Header.Get("Strict-Transport-Security") != "max-age=31536000; includeSubDomains; preload" {
		t.Fatalf("HSTS = %q, want max-age=31536000; includeSubDomains; preload", resp.Header.Get("Strict-Transport-Security"))
	}
	if resp.Header.Get("Cross-Origin-Opener-Policy") != "same-origin-allow-popups" {
		t.Fatalf("COOP = %q, want same-origin-allow-popups", resp.Header.Get("Cross-Origin-Opener-Policy"))
	}
	if resp.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatalf("CORP = %q, want same-origin", resp.Header.Get("Cross-Origin-Resource-Policy"))
	}
	if resp.Header.Get("Permissions-Policy") != "camera=(), microphone=(), geolocation=(), payment=(), usb=(), browsing-topics=()" {
		t.Fatalf("Permissions-Policy = %q", resp.Header.Get("Permissions-Policy"))
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("missing CSP header")
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("/api/auth/me Cache-Control = %q, want no-store", resp.Header.Get("Cache-Control"))
	}
	if resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", resp.Header.Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(bytes.NewReader(rawBody))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	decompressed, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || !strings.Contains(string(decompressed), `"iap_required":false`) {
		t.Fatalf("unexpected decompressed JSON: %q err=%v", string(decompressed), err)
	}

	// Static JS/CSS caching + gzip.
	jsReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/i18n.js", nil)
	jsReq.Header.Set("Accept-Encoding", "gzip")
	jsResp, err := rawClient.Do(jsReq)
	if err != nil {
		t.Fatalf("GET /i18n.js: %v", err)
	}
	_, _ = io.Copy(io.Discard, jsResp.Body)
	_ = jsResp.Body.Close()
	if jsResp.Header.Get("Cache-Control") != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf("/i18n.js Cache-Control = %q", jsResp.Header.Get("Cache-Control"))
	}
	if jsResp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("/i18n.js Content-Encoding = %q, want gzip", jsResp.Header.Get("Content-Encoding"))
	}

	// QR PNG keeps public max-age=3600 and is not gzipped.
	qrReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/rooms/"+room.Code+"/qr", nil)
	qrReq.Header.Set("Accept-Encoding", "gzip")
	qrResp, err := rawClient.Do(qrReq)
	if err != nil {
		t.Fatalf("GET /qr: %v", err)
	}
	_, _ = io.Copy(io.Discard, qrResp.Body)
	_ = qrResp.Body.Close()
	if qrResp.Header.Get("Cache-Control") != "public, max-age=3600" {
		t.Fatalf("/qr Cache-Control = %q", qrResp.Header.Get("Cache-Control"))
	}
	if qrResp.Header.Get("Content-Encoding") == "gzip" {
		t.Fatal("PNG /qr response should not be gzipped")
	}

	// Rate limit on POST /api/rooms/{code}/join resists X-Forwarded-For spoofing.
	// Drain bodies for keep-alive reuse and send a bounded concurrent burst so
	// heavy -race CPU contention cannot refill tokens faster than sequential I/O.
	burstClient := &http.Client{
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 16,
		},
	}
	defer burstClient.CloseIdleConnections()

	const (
		joinAttempts = 160
		joinWorkers  = 8
	)
	var (
		got429     atomic.Bool
		retryAfter atomic.Value
		nextIdx    atomic.Int64
		errMu      sync.Mutex
		firstErr   error
		wg         sync.WaitGroup
	)
	for w := 0; w < joinWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !got429.Load() {
				i := nextIdx.Add(1) - 1
				if i >= joinAttempts {
					return
				}
				joinReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms/"+room.Code+"/join", strings.NewReader(`{"name":"Player"}`))
				joinReq.Header.Set("Content-Type", "application/json")
				// Spoofed prefix changes every request; rightmost real IP stays constant.
				joinReq.Header.Set("X-Forwarded-For", fmt.Sprintf("198.51.100.%d, 203.0.113.77", (i%250)+1))
				jResp, err := burstClient.Do(joinReq)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("join %d: %w", i, err)
					}
					errMu.Unlock()
					return
				}
				_, _ = io.Copy(io.Discard, jResp.Body)
				_ = jResp.Body.Close()
				if jResp.StatusCode == http.StatusTooManyRequests {
					retryAfter.Store(jResp.Header.Get("Retry-After"))
					got429.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if !got429.Load() {
		t.Fatal("expected 429 Too Many Requests after exceeding join burst from same client IP")
	}
	if got, _ := retryAfter.Load().(string); got != "5" {
		t.Fatalf("429 Retry-After = %q, want 5", got)
	}
}

func TestAllowedOriginPatternsFromConfig(t *testing.T) {
	if got := allowedOriginPatterns("", "", ""); len(got) != 0 {
		t.Fatalf("expected empty origins when unconfigured, got %v", got)
	}

	got := allowedOriginPatterns(
		"https://quiz.example.com",
		"https://host.quiz.example.com",
		"https://extra.example.com:8443, localhost:8080, *, *.evil.com, QUIZ.EXAMPLE.COM",
	)
	want := []string{
		"quiz.example.com",
		"host.quiz.example.com",
		"extra.example.com:8443",
		"localhost:8080",
	}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}

func TestAnalyticsInjectionAndCSP(t *testing.T) {
	if got := parseGAMeasurementID("G-BAD<script>"); got != "" {
		t.Fatalf("expected invalid GA_MEASUREMENT_ID to be rejected, got %q", got)
	}
	if got := parseGAMeasurementID(" g-exampletag1 "); got != "G-EXAMPLETAG1" {
		t.Fatalf("parseGAMeasurementID normalization = %q, want G-EXAMPLETAG1", got)
	}
	if got := parseGACookieDomain("example.com;evil"); got != "" {
		t.Fatalf("expected invalid GA_COOKIE_DOMAIN to be rejected, got %q", got)
	}
	if got := parseGACookieDomain(" .EXAMPLE.COM "); got != "example.com" {
		t.Fatalf("parseGACookieDomain normalization = %q, want example.com", got)
	}

	signer, err := auth.NewSigner("analytics-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	origins := allowedOriginPatterns("https://quiz.example.com", "https://host.quiz.example.com", "")

	// 1. Disabled analytics emits zero GA tags/scripts and preserves strict CSP.
	disabledMux := http.NewServeMux()
	disabledSrv := httptest.NewServer(buildAppHandler(disabledMux, hub, signer, iap, nil, nil, "https://quiz.example.com", "https://host.quiz.example.com", origins, "", ""))
	defer disabledSrv.Close()

	for _, p := range []string{"/", "/host"} {
		resp, err := http.Get(disabledSrv.URL + p)
		if err != nil {
			t.Fatalf("GET %s (disabled): %v", p, err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		body := string(bodyBytes)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", p, resp.StatusCode)
		}
		if strings.Contains(body, `name="sq-ga-id"`) || strings.Contains(body, `./analytics.js`) {
			t.Fatalf("GET %s unexpectedly injected GA tags when disabled", p)
		}
		for _, wantPrivacy := range []string{`id="privacy-dialog"`, `id="privacy-open-btn"`} {
			if !strings.Contains(body, wantPrivacy) {
				t.Fatalf("GET %s (disabled) missing %q", p, wantPrivacy)
			}
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if strings.Contains(csp, "googletagmanager.com") || strings.Contains(csp, "google-analytics.com") {
			t.Fatalf("GET %s CSP unexpectedly includes Google Analytics when disabled: %q", p, csp)
		}
	}

	// 2. Enabled analytics injects meta tags, analytics.js, consent trigger, and extends CSP.
	enabledMux := http.NewServeMux()
	enabledSrv := httptest.NewServer(buildAppHandler(enabledMux, hub, signer, iap, nil, nil, "https://quiz.example.com", "https://host.quiz.example.com", origins, "G-EXAMPLETAG1", "example.com"))
	defer enabledSrv.Close()

	for _, p := range []string{"/", "/index.html", "/host"} {
		resp, err := http.Get(enabledSrv.URL + p)
		if err != nil {
			t.Fatalf("GET %s (enabled): %v", p, err)
		}
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		body := string(bodyBytes)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", p, resp.StatusCode)
		}
		for _, want := range []string{
			`<meta name="sq-ga-id" content="G-EXAMPLETAG1">`,
			`<meta name="sq-ga-domain" content="example.com">`,
			`<script defer src="./analytics.js?v=` + assetHashes["analytics.js"] + `"></script>`,
			`data-nd-consent`,
			`id="privacy-dialog"`,
			`id="privacy-open-btn"`,
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("GET %s missing %q", p, want)
			}
		}
		csp := resp.Header.Get("Content-Security-Policy")
		for _, wantCSP := range []string{
			"https://www.googletagmanager.com",
			"https://*.googletagmanager.com",
			"https://*.google-analytics.com",
			"https://*.analytics.google.com",
		} {
			if !strings.Contains(csp, wantCSP) {
				t.Fatalf("GET %s CSP missing %q: %q", p, wantCSP, csp)
			}
		}
	}

	jsResp, err := http.Get(enabledSrv.URL + "/analytics.js")
	if err != nil {
		t.Fatalf("GET /analytics.js: %v", err)
	}
	_ = jsResp.Body.Close()
	if jsResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /analytics.js status = %d, want 200", jsResp.StatusCode)
	}
	if jsResp.Header.Get("Cache-Control") != "public, max-age=300, stale-while-revalidate=600" {
		t.Fatalf("/analytics.js Cache-Control = %q", jsResp.Header.Get("Cache-Control"))
	}

	proxyCSPHandler := securityHeadersMiddleware(buildContentSecurityPolicy(true, false), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	proxyRec := httptest.NewRecorder()
	proxyCSPHandler.ServeHTTP(proxyRec, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(proxyRec.Header().Get("Content-Security-Policy"), "https://www.googletagmanager.com") {
		t.Fatalf("proxy CSP missing googletagmanager.com: %q", proxyRec.Header().Get("Content-Security-Policy"))
	}
}

func TestGooglePickerConfigAuthMeCreateRoomAndCSP(t *testing.T) {
	signer, err := auth.NewSigner("picker-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	origins := allowedOriginPatterns("https://quiz.example.com", "https://host.quiz.example.com", "")
	publicIAP := auth.NewIAPVerifier(auth.IAPConfig{Required: false})

	// 1. Unconfigured picker: picker_configured=false and no Google Picker origins in CSP.
	unconfiguredMux := http.NewServeMux()
	unconfiguredSrv := httptest.NewServer(buildAppHandler(unconfiguredMux, hub, signer, publicIAP, nil, nil, "https://quiz.example.com", "", origins, "", "", pickerConfig{}))
	defer unconfiguredSrv.Close()

	resp, err := http.Get(unconfiguredSrv.URL + "/api/auth/me")
	if err != nil {
		t.Fatalf("GET /api/auth/me (unconfigured): %v", err)
	}
	var authMeUnconf map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&authMeUnconf); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode /api/auth/me (unconfigured): %v", err)
	}
	_ = resp.Body.Close()
	if got, _ := authMeUnconf["picker_configured"].(bool); got {
		t.Fatalf("picker_configured = true when unconfigured")
	}

	rootResp, err := http.Get(unconfiguredSrv.URL + "/")
	if err != nil {
		t.Fatalf("GET / (unconfigured): %v", err)
	}
	_ = rootResp.Body.Close()
	if csp := rootResp.Header.Get("Content-Security-Policy"); strings.Contains(csp, "https://apis.google.com") || strings.Contains(csp, "frame-src") {
		t.Fatalf("unconfigured CSP unexpectedly allows Picker origins: %q", csp)
	}

	// 2. Configured picker on public server exposes config and Picker CSP.
	pCfg := pickerConfig{
		ClientID: "picker-client.apps.googleusercontent.com",
		APIKey:   "mock-picker-api-key-for-tests",
		AppID:    "123456789012",
	}
	configuredMux := http.NewServeMux()
	configuredSrv := httptest.NewServer(buildAppHandler(configuredMux, hub, signer, publicIAP, nil, nil, "https://quiz.example.com", "", origins, "", "", pCfg))
	defer configuredSrv.Close()

	resp, err = http.Get(configuredSrv.URL + "/api/auth/me")
	if err != nil {
		t.Fatalf("GET /api/auth/me (configured): %v", err)
	}
	var authMeConf map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&authMeConf); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode /api/auth/me (configured): %v", err)
	}
	_ = resp.Body.Close()
	if got, _ := authMeConf["picker_configured"].(bool); !got {
		t.Fatalf("picker_configured = false, want true (body=%v)", authMeConf)
	}
	if authMeConf["picker_client_id"] != pCfg.ClientID || authMeConf["picker_api_key"] != pCfg.APIKey || authMeConf["picker_app_id"] != pCfg.AppID {
		t.Fatalf("unexpected picker fields in /api/auth/me: %v", authMeConf)
	}

	// 3. IAP-protected server hides Picker config from unauthenticated callers.
	protectedIAP := auth.NewIAPVerifier(auth.IAPConfig{Required: true, Audience: "/projects/1/apps/sq"})
	protectedMux := http.NewServeMux()
	protectedSrv := httptest.NewServer(buildAppHandler(protectedMux, hub, signer, protectedIAP, nil, nil, "https://quiz.example.com", "https://host.quiz.example.com", origins, "", "", pCfg))
	defer protectedSrv.Close()

	resp, err = http.Get(protectedSrv.URL + "/api/auth/me")
	if err != nil {
		t.Fatalf("GET /api/auth/me (protected unauth): %v", err)
	}
	var authMeProtected map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&authMeProtected); err != nil {
		_ = resp.Body.Close()
		t.Fatalf("decode /api/auth/me (protected): %v", err)
	}
	_ = resp.Body.Close()
	if got, _ := authMeProtected["picker_configured"].(bool); got {
		t.Fatalf("expected picker_configured=false for unauthenticated IAP request, got %v", authMeProtected)
	}
	if _, leaked := authMeProtected["picker_api_key"]; leaked {
		t.Fatalf("expected no picker_api_key leaked to unauthenticated IAP caller")
	}

	// 4. Picker CSP emits required script, connect, style-src-elem (no 'unsafe-inline'), style-src-attr, frame, and form-action origins.
	pickerCSP := buildContentSecurityPolicy(true, true)
	for _, wantCSP := range []string{
		"https://apis.google.com",
		"https://accounts.google.com",
		"https://docs.google.com",
		"https://www.googleapis.com",
		"https://content.googleapis.com",
		"style-src-elem 'self' https://fonts.googleapis.com https://accounts.google.com;",
		"style-src-attr 'unsafe-inline';",
		"frame-src 'self' https://docs.google.com https://accounts.google.com https://content.googleapis.com https://apis.google.com;",
		"form-action 'self' https://docs.google.com;",
		"https://www.googletagmanager.com",
	} {
		if !strings.Contains(pickerCSP, wantCSP) {
			t.Fatalf("picker CSP missing %q: %q", wantCSP, pickerCSP)
		}
	}
	if strings.Contains(pickerCSP, "style-src-elem 'self' https://fonts.googleapis.com https://accounts.google.com 'unsafe-inline'") || strings.Contains(pickerCSP, "style-src ") {
		t.Fatalf("picker CSP must not allow 'unsafe-inline' in style-src-elem: %q", pickerCSP)
	}

	// 5. LoadFromURLWithOAuthAndBase sends Bearer token and maps 401 -> ErrOAuthTokenExpired.
	fakeSheets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer mock-picker-access-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"valueRanges":[{"range":"Meta!A1:D2","values":[["title"],["Picker Quiz"]]},{"range":"Questions!A1:E2","values":[["type","question","option_a","option_b","correct_option"],["mcq","2+2?","3","4","B"]]}]}`))
	}))
	defer fakeSheets.Close()

	spec, err := sheets.LoadFromURLWithOAuthAndBase(context.Background(), "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", "mock-picker-access-token", fakeSheets.URL)
	if err != nil {
		t.Fatalf("LoadFromURLWithOAuthAndBase valid token: %v", err)
	}
	if spec.Title != "Picker Quiz" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	_, err = sheets.LoadFromURLWithOAuthAndBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "expired-tok", fakeSheets.URL)
	if err == nil || !strings.Contains(err.Error(), sheets.ErrOAuthTokenExpired.Error()) {
		t.Fatalf("expected ErrOAuthTokenExpired, got %v", err)
	}
}

func TestStrictCSPAndCSRFOriginGuard(t *testing.T) {
	signer, err := auth.NewSigner("csrf-csp-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hub := game.NewHub(10*time.Minute, time.Minute)
	defer hub.Close()
	origins := allowedOriginPatterns("https://quiz.example.com", "", "")
	iap := auth.NewIAPVerifier(auth.IAPConfig{Required: false})

	mux := http.NewServeMux()
	srv := httptest.NewServer(buildAppHandler(mux, hub, signer, iap, nil, nil, "https://quiz.example.com", "", origins, "", ""))
	defer srv.Close()

	// 1. Strict CSP has no 'unsafe-inline' in script-src and serves externalized scripts.
	rootResp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	_ = rootResp.Body.Close()
	csp := rootResp.Header.Get("Content-Security-Policy")
	if strings.Contains(csp, "script-src 'self' 'unsafe-inline'") {
		t.Fatalf("CSP script-src must not allow 'unsafe-inline': %q", csp)
	}
	for _, scriptPath := range []string{"/theme-init.js", "/core.js"} {
		r, err := http.Get(srv.URL + scriptPath)
		if err != nil || r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: err=%v resp=%v", scriptPath, err, r)
		}
		_ = r.Body.Close()
	}

	// 2. Cross-origin POST /api/rooms is rejected with 403.
	badReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", strings.NewReader(`{"demo":true}`))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("Origin", "https://evil.example")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("POST /api/rooms cross-origin: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/rooms status = %d, want 403", badResp.StatusCode)
	}

	// 3. Allowed origin succeeds.
	okReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/rooms", strings.NewReader(`{"demo":true}`))
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("Origin", "https://quiz.example.com")
	okResp, err := http.DefaultClient.Do(okReq)
	if err != nil {
		t.Fatalf("POST /api/rooms allowed origin: %v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusCreated {
		t.Fatalf("allowed-origin POST /api/rooms status = %d, want 201", okResp.StatusCode)
	}
}
