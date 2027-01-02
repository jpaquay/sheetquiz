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
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func makeR255TestIAPVerifierAndJWT(t *testing.T, audience, adminEmail string, proxySecret []byte) (*auth.IAPVerifier, string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}
	pad32 := func(b []byte) []byte {
		if len(b) >= 32 {
			return b[len(b)-32:]
		}
		out := make([]byte, 32)
		copy(out[32-len(b):], b)
		return out
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k-r255",
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(pad32(priv.PublicKey.X.Bytes())),
				"y":   base64.RawURLEncoding.EncodeToString(pad32(priv.PublicKey.Y.Bytes())),
			}},
		})
	}))
	t.Cleanup(jwkSrv.Close)

	verifier := auth.NewIAPVerifier(auth.IAPConfig{
		Required:          true,
		Audience:          audience,
		AdminEmails:       auth.ParseAdminEmails(adminEmail),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: proxySecret,
	})

	now := time.Now().UTC().Unix()
	hdrBytes, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": "k-r255"})
	claimBytes, _ := json.Marshal(map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   audience,
		"sub":   "sub-r255",
		"email": adminEmail,
		"iat":   now - 5,
		"exp":   now + 300,
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(claimBytes)
	digest := sha256.Sum256([]byte(signingInput))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign JWT: %v", err)
	}
	sig := append(pad32(rInt.Bytes()), pad32(sInt.Bytes())...)
	return verifier, signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestServerHardenR255HostProxyHeaderIsolationAndMultiIAP(t *testing.T) {
	type capturedReq struct {
		path    string
		host    string
		headers http.Header
	}
	var (
		mu       sync.Mutex
		captured []capturedReq
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		captured = append(captured, capturedReq{
			path:    r.URL.Path,
			host:    r.Host,
			headers: r.Header.Clone(),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	target, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatalf("parse upstream URL: %v", err)
	}
	proxySecret := []byte("r255-proxy-shared-secret")

	// 1. Multi-value IAP header must NOT be attested or forwarded as X-SheetQuiz-* headers.
	noIAPProxy := newHostProxyHandler(target, nil, proxySecret)
	reqMulti := httptest.NewRequest(http.MethodGet, "http://public.example.test/api/auth/me", nil)
	reqMulti.RemoteAddr = "203.0.113.9:1234"
	reqMulti.Host = "public.example.test"
	reqMulti.Header.Add(auth.IAPAssertionHeader, "jwt-one")
	reqMulti.Header.Add(auth.IAPAssertionHeader, "jwt-two")
	reqMulti.Header.Set("X-ShEeTqUiZ-Custom", "spoofed")
	reqMulti.Header.Set("X-SheetQuiz-Proxy-Auth", "spoofed-auth")
	reqMulti.Header.Set("X-SheetQuiz-IAP-Assertion", "spoofed-jwt")
	reqMulti.Header.Set("X-Forwarded-Host", "evil.example.test")
	reqMulti.Header.Set("X-Forwarded-Proto", "https")
	recMulti := httptest.NewRecorder()
	noIAPProxy.ServeHTTP(recMulti, reqMulti)
	if recMulti.Code != http.StatusOK {
		t.Fatalf("noIAPProxy multi status = %d, want 200", recMulti.Code)
	}

	// 2. Trusted proxy hop sets X-Forwarded-Proto=https and signs single IAP JWT.
	verifier, validJWT := makeR255TestIAPVerifierAndJWT(t, "/projects/1/apps/test", "admin@example.test", proxySecret)
	mux := http.NewServeMux()
	fullProxy := buildHostProxyHandler(mux, target, verifier, proxySecret, buildContentSecurityPolicy(false, false, false))

	// Local security.txt served without hitting upstream.
	reqSec := httptest.NewRequest(http.MethodGet, "http://public.example.test/.well-known/security.txt", nil)
	reqSec.RemoteAddr = "203.0.113.9:1234"
	recSec := httptest.NewRecorder()
	fullProxy.ServeHTTP(recSec, reqSec)
	if recSec.Code != http.StatusOK {
		t.Fatalf("security.txt status = %d, want 200", recSec.Code)
	}
	if recSec.Header().Get("Content-Security-Policy") == "" || recSec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers on security.txt: %v", recSec.Header())
	}

	// Spoofed X-SheetQuiz-Proxy-Auth without real IAP header must fail closed with 401.
	reqSpoof := httptest.NewRequest(http.MethodGet, "http://public.example.test/host", nil)
	reqSpoof.RemoteAddr = "100.64.0.10:1234"
	reqSpoof.Header.Set("X-ShEeTqUiZ-IAP-Assertion", validJWT)
	reqSpoof.Header.Set("X-ShEeTqUiZ-Proxy-Auth", auth.SignProxyAssertion(proxySecret, validJWT, time.Now().UTC()))
	recSpoof := httptest.NewRecorder()
	fullProxy.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusUnauthorized {
		t.Fatalf("spoofed proxy auth status = %d, want 401", recSpoof.Code)
	}

	// Valid single IAP header through trusted proxy hop succeeds and attaches verifiable attestation.
	reqOK := httptest.NewRequest(http.MethodGet, "http://public.example.test/host", nil)
	reqOK.RemoteAddr = "100.64.0.10:1234"
	reqOK.Host = "public.example.test"
	reqOK.Header.Set("X-Forwarded-Proto", "https")
	reqOK.Header.Set(auth.IAPAssertionHeader, validJWT)
	reqOK.Header.Set("X-ShEeTqUiZ-Noise", "drop-me")
	recOK := httptest.NewRecorder()
	fullProxy.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid IAP proxy status = %d, want 200", recOK.Code)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(captured) != 2 {
		t.Fatalf("upstream received %d requests, want 2", len(captured))
	}
	first := captured[0]
	if first.headers.Get(auth.ProxyIAPAssertionHeader) != "" || first.headers.Get(auth.ProxyAuthHeader) != "" {
		t.Fatalf("multi IAP headers must not be signed: %v", first.headers)
	}
	if first.headers.Get("X-Sheetquiz-Custom") != "" {
		t.Fatalf("mixed-case X-SheetQuiz-* header leaked: %v", first.headers)
	}
	if got := first.headers.Get("X-Forwarded-Host"); got != "public.example.test" {
		t.Fatalf("X-Forwarded-Host = %q, want public.example.test", got)
	}
	if got := first.headers.Get("X-Forwarded-Proto"); got != "http" {
		t.Fatalf("untrusted peer X-Forwarded-Proto = %q, want http", got)
	}
	if first.host != target.Host {
		t.Fatalf("upstream Host = %q, want %q", first.host, target.Host)
	}

	second := captured[1]
	if got := second.headers.Get("X-Forwarded-Proto"); got != "https" {
		t.Fatalf("trusted peer X-Forwarded-Proto = %q, want https", got)
	}
	if second.headers.Get("X-Sheetquiz-Noise") != "" {
		t.Fatalf("mixed-case noise header leaked: %v", second.headers)
	}
	gotJWT := second.headers.Get(auth.ProxyIAPAssertionHeader)
	gotAuth := second.headers.Get(auth.ProxyAuthHeader)
	if gotJWT != validJWT || !auth.VerifyProxyAssertion(proxySecret, gotJWT, gotAuth, time.Now().UTC()) {
		t.Fatalf("invalid proxied IAP attestation: jwtMatch=%v auth=%q", gotJWT == validJWT, gotAuth)
	}
}

func TestServerHardenR255CSRFOriginProxyAndWSAuthFailClosed(t *testing.T) {
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	guarded := csrfOriginGuard([]string{"allowed.example.test"}, okHandler)

	cases := []struct {
		name       string
		remoteAddr string
		host       string
		headers    http.Header
		want       int
	}{
		{
			name:       "same_host_no_origin_ok",
			remoteAddr: "203.0.113.1:5000",
			host:       "app.example.test",
			headers:    http.Header{},
			want:       http.StatusNoContent,
		},
		{
			name:       "no_origin_cross_site_blocked",
			remoteAddr: "203.0.113.1:5000",
			host:       "app.example.test",
			headers:    http.Header{"Sec-Fetch-Site": {"same-origin, cross-site"}},
			want:       http.StatusForbidden,
		},
		{
			name:       "dup_origin_blocked",
			remoteAddr: "203.0.113.1:5000",
			host:       "app.example.test",
			headers:    http.Header{"Origin": {"https://app.example.test", "https://app.example.test"}},
			want:       http.StatusForbidden,
		},
		{
			name:       "https_downgrade_blocked",
			remoteAddr: "100.64.0.1:5000",
			host:       "app.example.test",
			headers:    http.Header{"X-Forwarded-Proto": {"https"}, "Origin": {"http://app.example.test"}},
			want:       http.StatusForbidden,
		},
		{
			name:       "trusted_proxy_xfh_allowed",
			remoteAddr: "100.64.0.1:5000",
			host:       "internal:8080",
			headers:    http.Header{"X-Forwarded-Proto": {"https"}, "X-Forwarded-Host": {"edge.example.test"}, "Origin": {"https://edge.example.test"}},
			want:       http.StatusNoContent,
		},
		{
			name:       "trusted_proxy_comma_xfh_blocked",
			remoteAddr: "100.64.0.1:5000",
			host:       "internal:8080",
			headers:    http.Header{"X-Forwarded-Host": {"edge.example.test, other.example.test"}, "Origin": {"https://edge.example.test"}},
			want:       http.StatusForbidden,
		},
		{
			name:       "untrusted_peer_xfh_blocked",
			remoteAddr: "198.51.100.2:5000",
			host:       "internal:8080",
			headers:    http.Header{"X-Forwarded-Host": {"edge.example.test"}, "Origin": {"https://edge.example.test"}},
			want:       http.StatusForbidden,
		},
		{
			name:       "explicit_allowed_host_ok",
			remoteAddr: "203.0.113.1:5000",
			host:       "internal:8080",
			headers:    http.Header{"Origin": {"https://allowed.example.test"}},
			want:       http.StatusNoContent,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+tc.host+"/api/rooms", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Host = tc.host
			req.Header = tc.headers.Clone()
			rec := httptest.NewRecorder()
			guarded.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}

	// authenticateWS explicit token fail-closed & role hint checks.
	signer, err := auth.NewSigner("r255-ws-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	hostTok := signer.SignHost("ROOM1")
	playerTok := signer.SignPlayer("ROOM1", "p-1")
	otherRoomTok := signer.SignHost("ROOM2")

	wsReq := func(query string, cookies ...*http.Cookie) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://app.example.test/ws"+query, nil)
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}
	hostCookie := &http.Cookie{Name: auth.HostCookieName, Value: hostTok}
	playerCookie := &http.Cookie{Name: auth.PlayerCookieName, Value: playerTok}

	if _, _, ok := authenticateWS(wsReq("?room=ROOM1&token=bad", hostCookie), signer, "ROOM1"); ok {
		t.Fatal("invalid query token must not fall back to host cookie")
	}
	if _, _, ok := authenticateWS(wsReq("?room=ROOM1&token="+url.QueryEscape(otherRoomTok), hostCookie), signer, "ROOM1"); ok {
		t.Fatal("wrong-room query token must not fall back to host cookie")
	}
	if _, _, ok := authenticateWS(wsReq("?room=ROOM1&role=host&token="+url.QueryEscape(playerTok), hostCookie), signer, "ROOM1"); ok {
		t.Fatal("role-mismatched query token must fail closed")
	}
	if _, _, ok := authenticateWS(wsReq("?room=ROOM1&role=admin", hostCookie, playerCookie), signer, "ROOM1"); ok {
		t.Fatal("unknown role hint must fail closed")
	}
	if role, pid, ok := authenticateWS(wsReq("?room=ROOM1&role=player", hostCookie, playerCookie), signer, "ROOM1"); !ok || role != auth.RolePlayer || pid != "p-1" {
		t.Fatalf("role=player got (%q,%q,%v), want (player,p-1,true)", role, pid, ok)
	}
	if _, _, ok := authenticateWS(wsReq("?room=ROOM1&role=host", playerCookie), signer, "ROOM1"); ok {
		t.Fatal("role=host must not accept player cookie")
	}

	// decodeWSInbound choice omission vs explicit 0.
	if _, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","choice":0}`)); ok {
		t.Fatal("PLAYER_ANSWER without question_index must be rejected")
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2}`)); !ok || msg.QuestionIndex != 2 || msg.Choice != -1 {
		t.Fatalf("omitted choice got (%+v, %v), want q=2 choice=-1", msg, ok)
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":null}`)); !ok || msg.Choice != -1 {
		t.Fatalf("null choice got (%+v, %v), want choice=-1", msg, ok)
	}
	if msg, ok := decodeWSInbound([]byte(`{"type":"PLAYER_ANSWER","question_index":2,"choice":0}`)); !ok || msg.Choice != 0 {
		t.Fatalf("explicit choice=0 got (%+v, %v), want choice=0", msg, ok)
	}
}

func TestServerHardenR255CSVSanitizationAndMiddlewareEdges(t *testing.T) {
	// Formula injection prefixes with leading spaces/Cf/fullwidth/small variants.
	dangerous := []string{
		"=1+1",
		"+cmd",
		"-2+3",
		"@sum",
		"|calc",
		"\t=1",
		"\r=1",
		"\n=1",
		"\v=1",
		"\f=1",
		" \u200b\ufeff=1+1",
		"\u00a0\u22121",
		"\uff1d1",
		"\uff0b1",
		"\uff0d1",
		"\uff20x",
		"\uff5cx",
		"\ufe621",
		"\ufe631",
		"\ufe661",
	}
	for _, cell := range dangerous {
		got := sanitizeCSVCell(cell)
		if !strings.HasPrefix(got, "'") {
			t.Errorf("sanitizeCSVCell(%q) = %q, want leading apostrophe", cell, got)
		}
	}
	for _, safe := range []string{"", "Team Alpha", "Quiz 2027", "Café"} {
		if got := sanitizeCSVCell(safe); got != safe {
			t.Errorf("sanitizeCSVCell(%q) = %q, want unchanged", safe, got)
		}
	}

	// Filename sanitization.
	if got := sanitizeFilenameCode(`../a"b;c` + "\r\n" + "xyz123"); got != "123" {
		t.Fatalf("sanitizeFilenameCode = %q, want 123", got)
	}
	if got := sanitizeFilenameCode(strings.Repeat("A", 50)); len(got) != 32 {
		t.Fatalf("sanitizeFilenameCode len = %d, want 32", len(got))
	}
	if got := sanitizeFilenameCode("lower-only-!@#"); got != "ROOM" {
		t.Fatalf("sanitizeFilenameCode fallback = %q, want ROOM", got)
	}

	// handleCreateRoom input validation boundaries.
	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r255-create-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	createH := handleCreateRoom(hub, signer, nil, nil, pickerConfig{}, "https://quiz.example.test")

	badBodies := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
	}{
		{"unsupported_media_type", "text/plain", "hi", http.StatusUnsupportedMediaType},
		{"oversized_sheet_url", "application/json", fmt.Sprintf(`{"sheet_url":"https://docs.google.com/%s"}`, strings.Repeat("a", maxSheetURLLen+10)), http.StatusBadRequest},
		{"unsafe_picker_token", "application/json", `{"sheet_url":"https://docs.google.com/spreadsheets/d/abc","google_access_token":"tok\r\ninject"}`, http.StatusUnauthorized},
		{"missing_source", "application/json", `{"lang":"en"}`, http.StatusBadRequest},
	}
	for _, tc := range badBodies {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/rooms", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			rec := httptest.NewRecorder()
			createH.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}

	// acceptsGzip quality parsing edges.
	for _, tc := range []struct {
		hdr  string
		want bool
	}{
		{"", false},
		{"br, deflate", false},
		{"gzip;q=0", false},
		{"gzip;q=0.000", false},
		{"gzip;q=NaN", false},
		{"gzip;q=1.5", false},
		{"gzip;q=bad", false},
		{"gzip;q=0.5", true},
		{"br;q=1, GZIP;q=0.1", true},
	} {
		if got := acceptsGzip(tc.hdr); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
		}
	}

	// gzipMiddleware passes through 1xx interim responses and compresses final 200 text body.
	payload := strings.Repeat("hello hardening world ", 20)
	gzH := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusContinue)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, payload)
	}))
	gzReq := httptest.NewRequest(http.MethodGet, "/notes.txt", nil)
	gzReq.Header.Set("Accept-Encoding", "gzip")
	gzRec := &r255InterimRecorder{hdr: make(http.Header)}
	gzH.ServeHTTP(gzRec, gzReq)
	if len(gzRec.interim) != 1 || gzRec.interim[0] != http.StatusContinue || gzRec.code != http.StatusOK {
		t.Fatalf("unexpected interim=%v final=%d", gzRec.interim, gzRec.code)
	}
	if gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding, got %q", gzRec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzRec.body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v (rawLen=%d)", err, gzRec.body.Len())
	}
	defer gr.Close()
	decoded, err := io.ReadAll(gr)
	if err != nil || string(decoded) != payload {
		t.Fatalf("decoded gzip mismatch: err=%v len=%d rawLen=%d", err, len(decoded), gzRec.body.Len())
	}

	// 204 and 304 must never be gzip-encoded.
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified, http.StatusFound} {
		h := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(status)
		}))
		req := httptest.NewRequest(http.MethodGet, "/skip.txt", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") != "" {
			t.Fatalf("status %d must not set Content-Encoding", status)
		}
	}
}

func TestServerHardenR255ConcurrentRoomCreateJoinWSTrackerAndLimiter(t *testing.T) {
	// Ensure sheets package stays referenced cleanly via DemoQuiz sanity.
	if spec := sheets.DemoQuizForLang("en"); spec == nil || len(spec.Questions) == 0 {
		t.Fatal("expected non-empty demo quiz")
	}

	hub := game.NewHub(5*time.Minute, time.Minute)
	defer hub.Close()
	signer, err := auth.NewSigner("r255-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	mux := http.NewServeMux()
	app := buildAppHandler(mux, hub, signer, nil, nil, nil, "https://quiz.example.test", "", []string{"quiz.example.test"}, "", "")

	// Create one shared room via HTTP.
	createReq := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms", strings.NewReader(`{"demo":true,"lang":"en"}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("Origin", "https://quiz.example.test")
	createReq.RemoteAddr = "203.0.113.10:1234"
	createRec := httptest.NewRecorder()
	app.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create room status = %d, body=%s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		RoomCode  string `json:"room_code"`
		HostToken string `json:"host_token"`
	}
	if err := json.Unmarshal(createRec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}

	var limit int32 = 4
	tracker := &wsConnTracker{limit: &limit}
	limiter := newIPRateLimiterWithCap(100, time.Minute, 16)

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				// Join room + query room + session + export CSV.
				ip := fmt.Sprintf("198.51.100.%d:4000", (id*20+i)%250+1)
				jReq := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/rooms/"+created.RoomCode+"/join", strings.NewReader(fmt.Sprintf(`{"name":"Player %d-%d"}`, id, i)))
				jReq.Header.Set("Content-Type", "application/json")
				jReq.Header.Set("Origin", "https://quiz.example.test")
				jReq.RemoteAddr = ip
				jRec := httptest.NewRecorder()
				app.ServeHTTP(jRec, jReq)

				if i%4 == 0 {
					infoReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+created.RoomCode, nil)
					infoReq.RemoteAddr = ip
					app.ServeHTTP(httptest.NewRecorder(), infoReq)

					csvReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/rooms/"+created.RoomCode+"/export.csv", nil)
					csvReq.Header.Set("Authorization", "Bearer "+created.HostToken)
					csvReq.RemoteAddr = ip
					csvRec := httptest.NewRecorder()
					app.ServeHTTP(csvRec, csvReq)
					if csvRec.Code != http.StatusOK && csvRec.Code != http.StatusTooManyRequests {
						t.Errorf("export.csv unexpected status %d", csvRec.Code)
					}
				}

				// wsConnTracker acquire/release never exceeds cap or underflows.
				if tracker.acquire() {
					if cur := tracker.active.Load(); cur < 1 || cur > limit {
						t.Errorf("wsConnTracker active=%d out of [1,%d]", cur, limit)
					}
					tracker.release()
				}
				tracker.release() // extra release must clamp at 0

				// ipRateLimiter hard bucket cap and clientIP XFF resolution.
				_ = limiter.Allow(fmt.Sprintf("203.0.113.%d", (id*17+i)%64))
				xffReq := httptest.NewRequest(http.MethodGet, "/", nil)
				xffReq.RemoteAddr = "100.64.0.5:8080"
				xffReq.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.77, 10.0.0.1")
				if got := clientIP(xffReq); got != "203.0.113.77" {
					t.Errorf("clientIP = %q, want 203.0.113.77", got)
				}
				untrusted := httptest.NewRequest(http.MethodGet, "/", nil)
				untrusted.RemoteAddr = "198.51.100.99:9999"
				untrusted.Header.Set("X-Forwarded-For", "203.0.113.77")
				if got := clientIP(untrusted); got != "198.51.100.99" {
					t.Errorf("untrusted clientIP = %q, want 198.51.100.99", got)
				}
			}
		}(g)
	}
	wg.Wait()

	if cur := tracker.active.Load(); cur != 0 {
		t.Fatalf("wsConnTracker leaked active=%d", cur)
	}
	limiter.mu.Lock()
	nBuckets := len(limiter.buckets)
	limiter.mu.Unlock()
	if nBuckets > 16 {
		t.Fatalf("ipRateLimiter exceeded maxBuckets: %d > 16", nBuckets)
	}
	_ = context.Background()
}

type r255InterimRecorder struct {
	hdr     http.Header
	interim []int
	code    int
	body    bytes.Buffer
}

func (r *r255InterimRecorder) Header() http.Header { return r.hdr }

func (r *r255InterimRecorder) WriteHeader(status int) {
	if status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		r.interim = append(r.interim, status)
		return
	}
	if r.code == 0 {
		r.code = status
	}
}

func (r *r255InterimRecorder) Write(p []byte) (int, error) {
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(p)
}
