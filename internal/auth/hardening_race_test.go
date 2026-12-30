package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignerBoundsAndConcurrentRace(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("race-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	// Oversized token must be rejected before splitting/MAC computation.
	oversized := "h|ROOM1|" + strconv.FormatInt(base.Add(time.Hour).Unix(), 10) + "|" + strings.Repeat("a", maxSessionTokenLen)
	if _, _, ok := s.VerifyAt(oversized, "ROOM1", base); ok {
		t.Fatal("expected oversized session token to be rejected")
	}

	// Non-positive exp must be rejected even when now is Unix epoch or negative.
	zeroPayload := "h|ROOM1|0"
	zeroTok := zeroPayload + "|" + s.macHex(zeroPayload)
	if _, _, ok := s.VerifyAt(zeroTok, "ROOM1", time.Unix(-10, 0).UTC()); ok {
		t.Fatal("expected zero exp token to be rejected")
	}
	negPayload := "p|ROOM1|p1|-5"
	negTok := negPayload + "|" + s.macHex(negPayload)
	if _, _, ok := s.VerifyAt(negTok, "ROOM1", time.Unix(-10, 0).UTC()); ok {
		t.Fatal("expected negative exp token to be rejected")
	}

	// Whitespace-only playerID must be rejected even with a valid MAC.
	blankPlayerPayload := "p|ROOM1|   |" + strconv.FormatInt(base.Add(time.Hour).Unix(), 10)
	blankPlayerTok := blankPlayerPayload + "|" + s.macHex(blankPlayerPayload)
	if _, _, ok := s.VerifyAt(blankPlayerTok, "ROOM1", base); ok {
		t.Fatal("expected whitespace-only playerID token to be rejected")
	}

	// Nil and zero-value signers must fail closed without panicking.
	var nilSigner *Signer
	if nilSigner.SignHost("ROOM1") != "" || nilSigner.SignPlayer("ROOM1", "p1") != "" || nilSigner.KeyMaterial() != nil {
		t.Fatal("expected nil signer to return empty tokens and nil key material")
	}
	if _, _, ok := nilSigner.Verify("h|ROOM1|9999999999|aa", "ROOM1"); ok {
		t.Fatal("expected nil signer Verify to return false")
	}
	zeroSigner := &Signer{}
	if zeroSigner.SignHost("ROOM1") != "" || zeroSigner.SignPlayer("ROOM1", "p1") != "" || zeroSigner.KeyMaterial() != nil {
		t.Fatal("expected zero-value signer to fail closed")
	}
	if _, _, ok := zeroSigner.VerifyAt("h|ROOM1|9999999999|aa", "ROOM1", base); ok {
		t.Fatal("expected zero-value signer VerifyAt to return false")
	}

	// Sign* rejects control/whitespace chars, non-positive exp, and tokens exceeding maxSessionTokenLen.
	if got := s.SignHostWithTTL("ROOM\r\n1", time.Minute); got != "" {
		t.Fatalf("expected CRLF roomCode to be rejected, got %q", got)
	}
	if got := s.SignPlayerWithTTL("ROOM1", "p1\x00", time.Minute); got != "" {
		t.Fatalf("expected NUL playerID to be rejected, got %q", got)
	}
	if got := s.SignPlayerWithTTL("ROOM1", " p1 ", time.Minute); got != "" {
		t.Fatalf("expected whitespace-padded playerID to be rejected, got %q", got)
	}
	if got := s.SignPlayerWithTTL("ROOM1", strings.Repeat("a", maxSessionTokenLen), time.Minute); got != "" {
		t.Fatalf("expected oversized playerID to be rejected, got token len %d", len(got))
	}

	// Non-canonical expiration (leading '+') and oversized padded token/room fail closed.
	plusExpPayload := "h|ROOM1|+" + strconv.FormatInt(base.Add(time.Hour).Unix(), 10)
	plusExpTok := plusExpPayload + "|" + s.macHex(plusExpPayload)
	if _, _, ok := s.VerifyAt(plusExpTok, "ROOM1", base); ok {
		t.Fatal("expected non-canonical '+' exp token to be rejected")
	}
	validHost := s.SignHostWithTTL("ROOM1", time.Hour)
	if _, _, ok := s.VerifyAt(strings.Repeat(" ", maxSessionTokenLen)+validHost, "ROOM1", base); ok {
		t.Fatal("expected oversized whitespace-padded token to be rejected")
	}
	if _, _, ok := s.VerifyAt(validHost, strings.Repeat(" ", maxSessionTokenLen)+"ROOM1", base); ok {
		t.Fatal("expected oversized expectedRoom to be rejected")
	}

	// Concurrent sign/verify stress under -race.
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := fmt.Sprintf("RM%02d", id)
			pid := fmt.Sprintf("player-%d", id)
			for i := 0; i < 40; i++ {
				hTok := s.SignHostWithTTL(room, 5*time.Minute)
				if role, gotPID, ok := s.VerifyAt(hTok, room, base.Add(time.Minute)); !ok || role != RoleHost || gotPID != "" {
					errCh <- fmt.Errorf("host verify failed for %s: role=%q pid=%q ok=%v", room, role, gotPID, ok)
					return
				}
				if _, _, ok := s.VerifyAt(hTok, room, base.Add(5*time.Minute)); ok {
					errCh <- fmt.Errorf("expired host token accepted for %s", room)
					return
				}
				pTok := s.SignPlayerWithTTL(room, pid, 5*time.Minute)
				if role, gotPID, ok := s.VerifyAt(pTok, room, base.Add(time.Minute)); !ok || role != RolePlayer || gotPID != pid {
					errCh <- fmt.Errorf("player verify failed for %s/%s: role=%q pid=%q ok=%v", room, pid, role, gotPID, ok)
					return
				}
				if _, _, ok := s.VerifyAt(pTok, "OTHER", base); ok {
					errCh <- fmt.Errorf("cross-room player token accepted for %s", room)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func TestIAPBoundsClockSkewAndConcurrentRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)

	var fetchCount atomic.Int32
	var failRefresh atomic.Bool
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		if failRefresh.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k-hard",
				"kty": "EC",
				"crv": "P-256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			}},
		})
	}))
	defer jwkSrv.Close()

	var clockMu sync.Mutex
	cur := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		cur = ts
		clockMu.Unlock()
	}

	callerAdmins := map[string]struct{}{"  Admin@Example.com  ": {}}
	secret := []byte("0123456789abcdef0123456789abcdef")
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/sq",
		AdminEmails:       callerAdmins,
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	verifier.now = getNow

	// Mutating caller map after NewIAPVerifier must not grant/revoke access or race.
	callerAdmins["evil@example.com"] = struct{}{}
	delete(callerAdmins, "  Admin@Example.com  ")
	if !verifier.IsAllowedEmail("admin@example.com") {
		t.Fatal("expected defensive normalized copy of AdminEmails to keep admin@example.com")
	}
	if verifier.IsAllowedEmail("evil@example.com") {
		t.Fatal("mutating caller AdminEmails map must not affect verifier")
	}

	nowUnix := getNow().Unix()
	makeJWT := func(kid string, claims map[string]any) string {
		return signTestIAPJWT(t, priv, kid, claims)
	}
	validJWT := makeJWT("k-hard", map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   nowUnix - 5,
		"nbf":   nowUnix - 5,
		"exp":   nowUnix + 300,
	})

	// 1. Proxy attestation bounds: oversized JWT, oversized proxyAuth, and non-64-hex MAC fail closed.
	oversizedJWT := strings.Repeat("a", maxIAPTokenLen+1)
	if VerifyProxyAssertion(secret, oversizedJWT, SignProxyAssertion(secret, validJWT, getNow()), getNow()) {
		t.Fatal("expected oversized IAP JWT to be rejected by VerifyProxyAssertion")
	}
	oversizedAuth := strconv.FormatInt(nowUnix, 10) + "." + strings.Repeat("a", maxProxyAuthLen)
	if VerifyProxyAssertion(secret, validJWT, oversizedAuth, getNow()) {
		t.Fatal("expected oversized proxyAuth to be rejected by VerifyProxyAssertion")
	}
	for _, badAuth := range []string{
		strconv.FormatInt(nowUnix, 10) + "." + strings.Repeat("a", 62),
		strconv.FormatInt(nowUnix, 10) + "." + strings.Repeat("a", 66),
	} {
		if VerifyProxyAssertion(secret, validJWT, badAuth, getNow()) {
			t.Fatalf("expected non-64-hex proxyAuth %q to be rejected", badAuth)
		}
	}

	// 2. Embedded CR/LF/whitespace in JWT and oversized kid must be rejected.
	parts := strings.Split(validJWT, ".")
	wsJWT := parts[0] + "\n." + parts[1] + "." + parts[2]
	if _, err := verifier.VerifyToken(context.Background(), wsJWT, getNow()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected whitespace/newline JWT to fail with ErrIAPInvalidToken, got %v", err)
	}
	bigKidJWT := makeJWT(strings.Repeat("k", maxIAPKidLen+1), map[string]any{
		"iss":   "https://cloud.google.com/iap",
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   nowUnix - 5,
		"exp":   nowUnix + 300,
	})
	if _, err := verifier.VerifyToken(context.Background(), bigKidJWT, getNow()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected oversized kid JWT to fail with ErrIAPInvalidToken, got %v", err)
	}

	// 3. Exact 30s clock-skew boundary checks on exp, iat, and nbf.
	skewCases := []struct {
		name    string
		claims  map[string]any
		wantErr error
	}{
		{
			name:    "exp_at_minus_30_rejected",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix - 120, "exp": nowUnix - 30},
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "exp_at_minus_29_accepted",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix - 120, "exp": nowUnix - 29},
			wantErr: nil,
		},
		{
			name:    "iat_at_plus_30_accepted",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix + 30, "exp": nowUnix + 300},
			wantErr: nil,
		},
		{
			name:    "iat_at_plus_31_rejected",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix + 31, "exp": nowUnix + 300},
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "nbf_at_plus_30_accepted",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix - 5, "nbf": nowUnix + 30, "exp": nowUnix + 300},
			wantErr: nil,
		},
		{
			name:    "nbf_at_plus_31_rejected",
			claims:  map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "s", "email": "admin@example.com", "iat": nowUnix - 5, "nbf": nowUnix + 31, "exp": nowUnix + 300},
			wantErr: ErrIAPInvalidToken,
		},
	}
	for _, tc := range skewCases {
		t.Run(tc.name, func(t *testing.T) {
			tok := makeJWT("k-hard", tc.claims)
			_, gotErr := verifier.VerifyToken(context.Background(), tok, getNow())
			if tc.wantErr == nil && gotErr != nil {
				t.Fatalf("unexpected error: %v", gotErr)
			}
			if tc.wantErr != nil && !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("err = %v, want %v", gotErr, tc.wantErr)
			}
		})
	}

	// 4. Concurrent VerifyRequest (direct + proxied) and IsAllowedEmail under -race.
	proxySig := SignProxyAssertion(secret, validJWT, getNow())
	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				req := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
				if (id+i)%2 == 0 {
					req.Header.Set(IAPAssertionHeader, validJWT)
				} else {
					req.Header.Set(ProxyIAPAssertionHeader, validJWT)
					req.Header.Set(ProxyAuthHeader, proxySig)
				}
				if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
					errCh <- err
					return
				}
				if !verifier.IsAllowedEmail("admin@example.com") {
					errCh <- errors.New("admin email rejected concurrently")
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}

	// 5. Failed refresh with cached keys enters cooldown so upstream outage does not cause a fetch storm.
	baseFetches := fetchCount.Load()
	failRefresh.Store(true)
	setNow(getNow().Add(2 * time.Hour))
	unknownJWT := makeJWT("k-missing", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/sq",
		"sub":   "s",
		"email": "admin@example.com",
		"iat":   getNow().Unix() - 5,
		"exp":   getNow().Unix() + 300,
	})
	for i := 0; i < 5; i++ {
		if _, err := verifier.VerifyToken(context.Background(), unknownJWT, getNow()); err == nil {
			t.Fatal("expected unknown kid to fail during JWK outage")
		}
	}
	if got := fetchCount.Load() - baseFetches; got != 1 {
		t.Fatalf("failed JWK refresh with cached keys fetched %d times, want 1 (cooldown)", got)
	}
}

func TestGoogleOAuthBoundsNilAndConcurrentRace(t *testing.T) {
	var tokenCalls atomic.Int32
	var returnHugeToken atomic.Bool
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenCalls.Add(1)
			tok := "short-access-token"
			if returnHugeToken.Load() {
				tok = strings.Repeat("t", maxOAuthAccessTokenLen+1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": tok,
				"expires_in":   3600,
			})
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.com",
				"email_verified": true,
			})
		case "/revoke":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      oauthSrv.URL + "/auth",
		TokenURL:     oauthSrv.URL + "/token",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    []byte("oauth-hardening-race-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// Nil request safety.
	if _, ok := goAuth.ReadSession(nil); ok {
		t.Fatal("ReadSession(nil) must return false")
	}

	// Oversized and whitespace-containing ciphertext rejected before base64 decoding.
	var dst map[string]any
	if err := goAuth.openJSONWithAAD(strings.Repeat("a", maxOAuthCookieLen+1), &dst, oauthAADSession); err == nil {
		t.Fatal("expected oversized ciphertext to be rejected")
	}
	if err := goAuth.openJSONWithAAD("abcd\nefgh", &dst, oauthAADSession); err == nil {
		t.Fatal("expected newline ciphertext to be rejected")
	}

	// Oversized access_token rejected by exchangeCode.
	returnHugeToken.Store(true)
	if _, err := goAuth.exchangeCode(context.Background(), "c", "https://quiz.example.com/cb", "v"); err == nil {
		t.Fatal("expected oversized access_token to be rejected")
	}
	returnHugeToken.Store(false)
	tokenCalls.Store(0)

	// Helper to start an OAuth flow and return (state, cookie).
	startFlow := func() (string, *http.Cookie, error) {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
		rec := httptest.NewRecorder()
		goAuth.HandleStart(nil).ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			return "", nil, fmt.Errorf("start status = %d", rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			return "", nil, err
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				return loc.Query().Get("state"), c, nil
			}
		}
		return "", nil, errors.New("missing state cookie")
	}

	// Oversized state query param rejected cleanly.
	_, sc1, err := startFlow()
	if err != nil {
		t.Fatalf("startFlow: %v", err)
	}
	bigStateReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+strings.Repeat("s", maxOAuthStateLen+1)+"&code=ok", nil)
	bigStateReq.AddCookie(sc1)
	bigStateRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(bigStateRec, bigStateReq)
	if got := bigStateRec.Header().Get("Location"); got != "/host?oauth_error=state_mismatch" {
		t.Fatalf("oversized state redirect = %q, want /host?oauth_error=state_mismatch", got)
	}

	// Oversized code query param rejected cleanly without calling token endpoint.
	st2, sc2, err := startFlow()
	if err != nil {
		t.Fatalf("startFlow 2: %v", err)
	}
	bigCodeReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st2)+"&code="+strings.Repeat("c", maxOAuthCodeLen+1), nil)
	bigCodeReq.AddCookie(sc2)
	bigCodeRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(bigCodeRec, bigCodeReq)
	if got := bigCodeRec.Header().Get("Location"); got != "/host?oauth_error=invalid_code" {
		t.Fatalf("oversized code redirect = %q, want /host?oauth_error=invalid_code", got)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("expected 0 token calls for oversized code, got %d", tokenCalls.Load())
	}

	// Concurrent full flow under -race.
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				st, sc, err := startFlow()
				if err != nil {
					errCh <- err
					return
				}
				cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&code=ok", nil)
				cbReq.AddCookie(sc)
				cbRec := httptest.NewRecorder()
				goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
				if got := cbRec.Header().Get("Location"); got != "/host?oauth=connected" {
					errCh <- fmt.Errorf("callback redirect = %q", got)
					return
				}
				var sessCookie *http.Cookie
				for _, c := range cbRec.Result().Cookies() {
					if c.Name == GoogleOAuthCookieName {
						sessCookie = c
					}
				}
				if sessCookie == nil {
					errCh <- errors.New("missing oauth session cookie")
					return
				}
				readReq := httptest.NewRequest(http.MethodGet, "/", nil)
				readReq.AddCookie(sessCookie)
				if sess, ok := goAuth.ReadSession(readReq); !ok || sess.Email != "host@example.com" {
					errCh <- fmt.Errorf("ReadSession failed: ok=%v sess=%+v", ok, sess)
					return
				}
				discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
				discReq.AddCookie(sessCookie)
				discRec := httptest.NewRecorder()
				goAuth.HandleDisconnect().ServeHTTP(discRec, discReq)
				if discRec.Code != http.StatusOK {
					errCh <- fmt.Errorf("disconnect status = %d", discRec.Code)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func TestGoogleOAuthNonceVerificationRevokeRecoveryAndDuplicateParamsRace(t *testing.T) {
	makeIDToken := func(nonce string) string {
		hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
		claims, _ := json.Marshal(map[string]any{"nonce": nonce, "sub": "u1"})
		pl := base64.RawURLEncoding.EncodeToString(claims)
		return hdr + "." + pl + ".sig"
	}

	var mode atomic.Value
	mode.Store("ok")
	var revokeCount atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			m := mode.Load().(string)
			resp := map[string]any{
				"access_token": "tok-recovery",
				"expires_in":   3600,
				"token_type":   "Bearer",
			}
			switch m {
			case "bad_token_type":
				resp["token_type"] = "Basic"
			case "unsafe_token":
				resp["access_token"] = "tok\r\nX-Injected: 1"
			case "huge_id_token":
				resp["id_token"] = strings.Repeat("a", maxOAuthIDTokenLen+1)
			case "nonce_mismatch":
				resp["id_token"] = makeIDToken("wrong-nonce")
			case "malformed_id_token":
				resp["id_token"] = "not-a-jwt"
			case "nonce_ok":
				_ = r.ParseForm()
				resp["id_token"] = makeIDToken(r.FormValue("code"))
			}
			_ = json.NewEncoder(w).Encode(resp)
		case "/userinfo":
			if mode.Load().(string) == "userinfo_bad_email" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"email":          "not-an-email",
					"email_verified": true,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.com",
				"email_verified": true,
			})
		case "/revoke":
			revokeCount.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	// 1. Non-HTTP AuthURL fails with 500 instead of redirecting to javascript:.
	badAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      "javascript:alert(1)",
		CookieKey:    []byte("oauth-bad-scheme-cookie-key-32b"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth badAuth: %v", err)
	}
	badRec := httptest.NewRecorder()
	badAuth.HandleStart(nil).ServeHTTP(badRec, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/start", nil))
	if badRec.Code != http.StatusInternalServerError {
		t.Fatalf("non-http AuthURL status = %d, want 500", badRec.Code)
	}

	goAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      oauthSrv.URL + "/auth",
		TokenURL:     oauthSrv.URL + "/token",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    []byte("oauth-nonce-recovery-key-32bytes"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	startFlow := func() (string, string, *http.Cookie) {
		t.Helper()
		rec := httptest.NewRecorder()
		goAuth.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil))
		if rec.Code != http.StatusFound {
			t.Fatalf("start status = %d, want 302", rec.Code)
		}
		loc, _ := url.Parse(rec.Header().Get("Location"))
		var sc *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				sc = c
			}
		}
		if sc == nil {
			t.Fatal("missing state cookie")
		}
		return loc.Query().Get("state"), loc.Query().Get("nonce"), sc
	}

	// 2. exchangeCode rejects non-Bearer token_type, unsafe control chars, and oversized id_token.
	for _, m := range []string{"bad_token_type", "unsafe_token", "huge_id_token"} {
		mode.Store(m)
		if _, err := goAuth.exchangeCode(context.Background(), "c", "https://quiz.example.com/cb", "v"); err == nil {
			t.Fatalf("expected exchangeCode error for mode=%s", m)
		}
	}

	// 3. Duplicate state and code query parameters fail closed.
	st, _, sc := startFlow()
	dupStateReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&state=evil&code=ok", nil)
	dupStateReq.AddCookie(sc)
	dupStateRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(dupStateRec, dupStateReq)
	if got := dupStateRec.Header().Get("Location"); got != "/host?oauth_error=state_mismatch" {
		t.Fatalf("duplicate state redirect = %q, want /host?oauth_error=state_mismatch", got)
	}

	st2, _, sc2 := startFlow()
	dupCodeReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st2)+"&code=a&code=b", nil)
	dupCodeReq.AddCookie(sc2)
	dupCodeRec := httptest.NewRecorder()
	goAuth.HandleCallback(nil).ServeHTTP(dupCodeRec, dupCodeReq)
	if got := dupCodeRec.Header().Get("Location"); got != "/host?oauth_error=invalid_code" {
		t.Fatalf("duplicate code redirect = %q, want /host?oauth_error=invalid_code", got)
	}

	// 4. id_token nonce mismatch, malformed id_token, and invalid userinfo email trigger best-effort token revoke.
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"nonce_mismatch", "/host?oauth_error=nonce_mismatch"},
		{"malformed_id_token", "/host?oauth_error=nonce_mismatch"},
		{"userinfo_bad_email", "/host?oauth_error=userinfo_failed"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			mode.Store(tc.mode)
			before := revokeCount.Load()
			s, _, cookie := startFlow()
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(s)+"&code=ok", nil)
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			goAuth.HandleCallback(nil).ServeHTTP(rec, req)
			if got := rec.Header().Get("Location"); got != tc.want {
				t.Fatalf("redirect = %q, want %q", got, tc.want)
			}
			if revokeCount.Load() != before+1 {
				t.Fatalf("expected best-effort revoke on %s: got delta %d", tc.mode, revokeCount.Load()-before)
			}
		})
	}

	// 5. Valid matching id_token nonce succeeds concurrently under -race.
	mode.Store("nonce_ok")
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				rec := httptest.NewRecorder()
				goAuth.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil))
				loc, _ := url.Parse(rec.Header().Get("Location"))
				s, n := loc.Query().Get("state"), loc.Query().Get("nonce")
				var cookie *http.Cookie
				for _, c := range rec.Result().Cookies() {
					if c.Name == oauthStateCookieName {
						cookie = c
					}
				}
				if cookie == nil {
					errCh <- errors.New("missing state cookie")
					return
				}
				cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(s)+"&code="+url.QueryEscape(n), nil)
				cbReq.AddCookie(cookie)
				cbRec := httptest.NewRecorder()
				goAuth.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
				if got := cbRec.Header().Get("Location"); got != "/host?oauth=connected" {
					errCh <- fmt.Errorf("nonce_ok redirect = %q", got)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}

	// 6. ReadSession rejects cookies containing unsafe control chars in access token.
	badSess, _ := goAuth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.com",
		AccessToken: "tok\nheader",
		ExpiresAt:   goAuth.now().UTC().Add(time.Hour).Unix(),
	}, oauthAADSession)
	badSessReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badSessReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: badSess})
	if _, ok := goAuth.ReadSession(badSessReq); ok {
		t.Fatal("ReadSession must reject access token with control chars")
	}
}

func TestIAPHeaderSmugglingClaimBoundsAndJWKFilteringRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	xBytes, yBytes := make([]byte, 32), make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBytes)
	priv.PublicKey.Y.FillBytes(yBytes)
	xB64 := base64.RawURLEncoding.EncodeToString(xBytes)
	yB64 := base64.RawURLEncoding.EncodeToString(yBytes)

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				{"kid": "k-enc", "kty": "EC", "crv": "P-256", "use": "enc", "x": xB64, "y": yB64},
				{"kid": "k-es384", "kty": "EC", "crv": "P-256", "alg": "ES384", "x": xB64, "y": yB64},
				{"kid": "k-bad\r\n", "kty": "EC", "crv": "P-256", "x": xB64, "y": yB64},
				{"kid": strings.Repeat("z", maxIAPKidLen+1), "kty": "EC", "crv": "P-256", "x": xB64, "y": yB64},
				{"kid": "k-sig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": xB64, "y": yB64},
			},
		})
	}))
	defer jwkSrv.Close()

	// ParseAdminEmails drops entries containing control characters or internal whitespace.
	admins := ParseAdminEmails("admin@example.com, bad\r\n@example.com, bad email@example.com, \x00evil@example.com")
	if len(admins) != 1 {
		t.Fatalf("ParseAdminEmails len = %d, want 1 (%v)", len(admins), admins)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nowUnix := now.Unix()
	secret := []byte("0123456789abcdef0123456789abcdef")
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/sq",
		AdminEmails:       admins,
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	verifier.now = func() time.Time { return now }

	validJWT := signTestIAPJWT(t, priv, "k-sig", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/apps/sq",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.com",
		"iat":   nowUnix - 5,
		"nbf":   nowUnix - 5,
		"exp":   nowUnix + 300,
	})

	// 1. Duplicate non-empty IAP assertion and proxy headers fail closed.
	dupDirect := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	dupDirect.Header.Add(IAPAssertionHeader, "garbage")
	dupDirect.Header.Add(IAPAssertionHeader, validJWT)
	if _, err := verifier.VerifyRequest(context.Background(), dupDirect); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("duplicate IAP header err = %v, want ErrIAPInvalidToken", err)
	}

	sig := SignProxyAssertion(secret, validJWT, now)
	dupProxyJWT := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	dupProxyJWT.Header.Add(ProxyIAPAssertionHeader, validJWT)
	dupProxyJWT.Header.Add(ProxyIAPAssertionHeader, validJWT)
	dupProxyJWT.Header.Set(ProxyAuthHeader, sig)
	if _, err := verifier.VerifyRequest(context.Background(), dupProxyJWT); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("duplicate proxy JWT header err = %v, want ErrIAPInvalidProxyAuth", err)
	}

	dupProxyAuth := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	dupProxyAuth.Header.Set(ProxyIAPAssertionHeader, validJWT)
	dupProxyAuth.Header.Add(ProxyAuthHeader, "bad")
	dupProxyAuth.Header.Add(ProxyAuthHeader, sig)
	if _, err := verifier.VerifyRequest(context.Background(), dupProxyAuth); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("duplicate proxy auth header err = %v, want ErrIAPInvalidProxyAuth", err)
	}

	// 2. Non-canonical timestamp, uppercase hex MAC, and non-positive/oversized SignProxyAssertion fail closed.
	dot := strings.IndexByte(sig, '.')
	macHex := sig[dot+1:]
	for _, badSig := range []string{
		"+" + sig,
		"0" + sig,
		sig[:dot+1] + strings.ToUpper(macHex),
		"9223372036854775807." + macHex,
	} {
		if VerifyProxyAssertion(secret, validJWT, badSig, now) {
			t.Fatalf("expected non-canonical/overflow proxyAuth %q to fail", badSig)
		}
	}
	if SignProxyAssertion(secret, validJWT, time.Unix(0, 0).UTC()) != "" {
		t.Fatal("SignProxyAssertion must reject ts <= 0")
	}
	if SignProxyAssertion(secret, validJWT+" \n", now) != "" {
		t.Fatal("SignProxyAssertion must reject whitespace/newline JWT")
	}
	if SignProxyAssertion(secret, strings.Repeat("a", maxIAPTokenLen+1), now) != "" {
		t.Fatal("SignProxyAssertion must reject oversized JWT")
	}

	// 3. Unsupported RFC 7515 crit header, kid control chars, nbf >= exp, and control chars in claims fail closed.
	// crit header signed properly.
	critHdr, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": "k-sig", "crit": []string{"exp"}})
	validPay, _ := json.Marshal(map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "u1", "email": "admin@example.com",
		"iat": nowUnix - 5, "exp": nowUnix + 300,
	})
	critIn := base64.RawURLEncoding.EncodeToString(critHdr) + "." + base64.RawURLEncoding.EncodeToString(validPay)
	critTok := signRawES256(t, priv, critIn)
	if _, err := verifier.VerifyToken(context.Background(), critTok, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected crit header JWT to fail with ErrIAPInvalidToken, got %v", err)
	}

	// nbf >= exp with both within skew window must fail closed.
	nbfAfterExp := signTestIAPJWT(t, priv, "k-sig", map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "u1", "email": "admin@example.com",
		"iat": nowUnix - 20, "nbf": nowUnix + 10, "exp": nowUnix + 5,
	})
	if _, err := verifier.VerifyToken(context.Background(), nbfAfterExp, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected nbf >= exp JWT to fail with ErrIAPInvalidToken, got %v", err)
	}

	// Control characters inside email or sub claims must fail closed.
	for _, tc := range []map[string]any{
		{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "u1\r\ninject", "email": "admin@example.com", "iat": nowUnix - 5, "exp": nowUnix + 300},
		{"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "u1", "email": "admin\x00@example.com", "iat": nowUnix - 5, "exp": nowUnix + 300},
	} {
		tok := signTestIAPJWT(t, priv, "k-sig", tc)
		if _, err := verifier.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("expected control-char claim JWT to fail with ErrIAPInvalidToken, got %v", err)
		}
	}

	// 4. JWK filtering skipped non-sig, non-ES256, control-char, and oversized kids while keeping k-sig.
	for _, skippedKid := range []string{"k-enc", "k-es384"} {
		tok := signTestIAPJWT(t, priv, skippedKid, map[string]any{
			"iss": iapIssuer, "aud": "/projects/1/apps/sq", "sub": "u1", "email": "admin@example.com",
			"iat": nowUnix - 5, "exp": nowUnix + 300,
		})
		if _, err := verifier.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("expected filtered JWK %q to return ErrIAPUnknownKey, got %v", skippedKid, err)
		}
	}

	// 5. Concurrent VerifyRequest across valid, duplicate-header, and invalid tokens under -race.
	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	for g := 0; g < 12; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				switch (id + i) % 3 {
				case 0:
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set(IAPAssertionHeader, validJWT)
					if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
						errCh <- err
						return
					}
				case 1:
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Add(IAPAssertionHeader, validJWT)
					req.Header.Add(IAPAssertionHeader, validJWT)
					if _, err := verifier.VerifyRequest(context.Background(), req); !errors.Is(err, ErrIAPInvalidToken) {
						errCh <- fmt.Errorf("expected ErrIAPInvalidToken, got %v", err)
						return
					}
				case 2:
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set(ProxyIAPAssertionHeader, validJWT)
					req.Header.Set(ProxyAuthHeader, sig)
					if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
						errCh <- err
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func signRawES256(t *testing.T, priv *ecdsa.PrivateKey, signingInput string) string {
	t.Helper()
	h := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, h[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}
