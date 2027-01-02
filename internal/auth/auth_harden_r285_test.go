package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthHardenR285OAuthRedirectURLConflictingForwardedHost(t *testing.T) {
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id",
		ClientSecret: "dummy-client-secret",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// Single trusted X-Forwarded-Host is honored.
	reqSingle := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	reqSingle.Host = "internal.local"
	reqSingle.RemoteAddr = "127.0.0.1:4400"
	reqSingle.Header.Set("X-Forwarded-Proto", "https")
	reqSingle.Header.Set("X-Forwarded-Host", "quiz.example.test")
	if got := g.redirectURL(reqSingle); got != "https://quiz.example.test/api/oauth/google/callback" {
		t.Fatalf("single X-Forwarded-Host got %q", got)
	}

	// Single comma-separated X-Forwarded-Host uses the first hop.
	reqComma := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	reqComma.Host = "internal.local"
	reqComma.RemoteAddr = "127.0.0.1:4400"
	reqComma.Header.Set("X-Forwarded-Proto", "https")
	reqComma.Header.Set("X-Forwarded-Host", "edge.example.test, proxy.example.test")
	if got := g.redirectURL(reqComma); got != "https://edge.example.test/api/oauth/google/callback" {
		t.Fatalf("comma X-Forwarded-Host got %q", got)
	}

	// Conflicting multi-line X-Forwarded-Host headers must be rejected in favor of r.Host.
	reqConflict := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	reqConflict.Host = "app.example.test"
	reqConflict.RemoteAddr = "127.0.0.1:4400"
	reqConflict.Header.Set("X-Forwarded-Proto", "https")
	reqConflict.Header.Add("X-Forwarded-Host", "first.example.test")
	reqConflict.Header.Add("X-Forwarded-Host", "spoof.example.test")
	if got := g.redirectURL(reqConflict); got != "https://app.example.test/api/oauth/google/callback" {
		t.Fatalf("conflicting multi-line X-Forwarded-Host must fall back to r.Host, got %q", got)
	}

	// Blank duplicate X-Forwarded-Host line does not trigger conflict rejection.
	reqBlankDup := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	reqBlankDup.Host = "app.example.test"
	reqBlankDup.RemoteAddr = "127.0.0.1:4400"
	reqBlankDup.Header.Set("X-Forwarded-Proto", "https")
	reqBlankDup.Header.Add("X-Forwarded-Host", "   ")
	reqBlankDup.Header.Add("X-Forwarded-Host", "valid.example.test")
	if got := g.redirectURL(reqBlankDup); got != "https://valid.example.test/api/oauth/google/callback" {
		t.Fatalf("blank+single X-Forwarded-Host got %q", got)
	}

	// Untrusted RemoteAddr ignores X-Forwarded-Host.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
	reqUntrusted.Host = "app.example.test"
	reqUntrusted.RemoteAddr = "198.51.100.25:4400"
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	if got := g.redirectURL(reqUntrusted); got != "http://app.example.test/api/oauth/google/callback" {
		t.Fatalf("untrusted X-Forwarded-Host got %q", got)
	}

	// sanitizeHostHeader matrix.
	hostCases := []struct {
		in   string
		want string
	}{
		{"[::1]:8080", "[::1]:8080"},
		{"[2001:db8::1]", "[2001:db8::1]"},
		{"[::1]:0", ""},
		{"[::1]:65536", ""},
		{"example.test:080", ""},
		{"example.test:", ""},
		{"example.test:8443", "example.test:8443"},
		{"user@example.test", ""},
		{"example.test/path", ""},
		{"bad\u200b.example.test", ""},
		{strings.Repeat("a", 254), ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHostHeader(tc.in); got != tc.want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAuthHardenR285OAuthCallbackDisconnectAndSessionEdges(t *testing.T) {
	var (
		revokeCount atomic.Int32
		tokenResp   atomic.Value
		fixedNow    = time.Unix(1750000000, 0).UTC()
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tokenResp.Load().(string)))
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"email":"host-a@example.test","email_verified":true}`))
		case "/revoke":
			revokeCount.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id",
		ClientSecret: "dummy-client-secret",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		AuthURL:      "https://accounts.example.test/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo",
		RevokeURL:    srv.URL + "/revoke",
		CookieKey:    []byte("r285-dummy-oauth-cookie-key-bytes"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return fixedNow }

	startAndGetState := func(returnTo string) (stateCookie *http.Cookie, state, nonce string) {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start?return_to="+url.QueryEscape(returnTo), nil)
		rec := httptest.NewRecorder()
		g.HandleStart(nil)(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("start status = %d, want 302", rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse Location: %v", err)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil {
			t.Fatal("missing oauth state cookie")
		}
		return stateCookie, loc.Query().Get("state"), loc.Query().Get("nonce")
	}

	// Nonce mismatch revokes access token best-effort and redirects with nonce_mismatch.
	sc, state, _ := startAndGetState("/host")
	badPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`))
	idTok := "eyJhbGciOiJub25lIn0." + badPayload + ".sig"
	tokenResp.Store(fmt.Sprintf(`{"access_token":"dummy-tok-bad-nonce","expires_in":30,"token_type":"Bearer","id_token":"%s"}`, idTok))
	cbReq := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&code=dummy-code-1", nil)
	cbReq.AddCookie(sc)
	cbRec := httptest.NewRecorder()
	g.HandleCallback(nil)(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/host?oauth_error=nonce_mismatch" {
		t.Fatalf("nonce mismatch redirect = %d %q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if revokeCount.Load() != 1 {
		t.Fatalf("revokeCount = %d, want 1", revokeCount.Load())
	}

	// Valid flow with oversized ExpiresIn clamps session cookie MaxAge to maxOAuthSessionTTL.
	sc2, state2, nonce2 := startAndGetState("/host")
	goodPayload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"nonce":"%s"}`, nonce2)))
	goodIDTok := "eyJhbGciOiJub25lIn0." + goodPayload + ".sig"
	tokenResp.Store(fmt.Sprintf(`{"access_token":"dummy-tok-ok","expires_in":999999,"token_type":"Bearer","id_token":"%s"}`, goodIDTok))
	cbReq2 := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state2+"&code=dummy-code-2", nil)
	cbReq2.AddCookie(sc2)
	cbRec2 := httptest.NewRecorder()
	g.HandleCallback(nil)(cbRec2, cbReq2)
	if cbRec2.Code != http.StatusFound || cbRec2.Header().Get("Location") != "/host?oauth=connected" {
		t.Fatalf("ok callback redirect = %d %q", cbRec2.Code, cbRec2.Header().Get("Location"))
	}
	var sessCookie *http.Cookie
	for _, c := range cbRec2.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || sessCookie.MaxAge != maxOAuthSessionTTL {
		t.Fatalf("expected session cookie MaxAge=%d, got %+v", maxOAuthSessionTTL, sessCookie)
	}

	// AAD isolation: pasting state cookie into session cookie must fail ReadSession.
	reqAAD := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqAAD.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sc2.Value})
	if _, ok := g.ReadSession(reqAAD); ok {
		t.Fatal("state cookie must not decrypt under session AAD")
	}

	// ReadSession boundary: expiresAt == now+30 rejected; now+31 accepted; MaxInt64-10 rejected without overflow.
	sealed30, _ := g.sealJSONWithAAD(GoogleOAuthSession{Email: "host-a@example.test", AccessToken: "tok-30", ExpiresAt: fixedNow.Unix() + 30}, oauthAADSession)
	req30 := httptest.NewRequest(http.MethodGet, "/", nil)
	req30.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed30})
	if _, ok := g.ReadSession(req30); ok {
		t.Fatal("session expiring at now+30 must be rejected")
	}
	sealed31, _ := g.sealJSONWithAAD(GoogleOAuthSession{Email: "host-a@example.test", AccessToken: "tok-31", ExpiresAt: fixedNow.Unix() + 31}, oauthAADSession)
	req31 := httptest.NewRequest(http.MethodGet, "/", nil)
	req31.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed31})
	if _, ok := g.ReadSession(req31); !ok {
		t.Fatal("session expiring at now+31 must be accepted")
	}
	g.now = func() time.Time { return time.Unix(math.MaxInt64-10, 0).UTC() }
	if _, ok := g.ReadSession(req31); ok {
		t.Fatal("overflowing unixNow must be rejected")
	}

	// HandleDisconnect revokes and clears cookie even when session is expired.
	reqDisc := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	reqDisc.AddCookie(req30.Cookies()[0])
	recDisc := httptest.NewRecorder()
	g.HandleDisconnect()(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d, want 200", recDisc.Code)
	}
	if revokeCount.Load() != 2 {
		t.Fatalf("expected revoke on disconnect, got %d", revokeCount.Load())
	}
}

func makeR285SignedES256JWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	hEnc := base64.RawURLEncoding.EncodeToString(hb)
	cEnc := base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(hEnc + "." + cEnc))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return hEnc + "." + cEnc + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR285IAPJWKAmbiguityAndTokenEdges(t *testing.T) {
	keyA, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	keyB1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	keyB2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	keyC, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)

	encCoord := func(v *big.Int) string {
		b := make([]byte, 32)
		v.FillBytes(b)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	oversizedX := base64.RawURLEncoding.EncodeToString(make([]byte, 33))

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{
			"keys": []map[string]any{
				{"kid": "kid-a", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(keyA.X), "y": encCoord(keyA.Y)},
				{"kid": "kid-b", "kty": "EC", "crv": "P-256", "x": encCoord(keyB1.X), "y": encCoord(keyB1.Y)},
				{"kid": "kid-b", "kty": "EC", "crv": "P-256", "x": encCoord(keyB2.X), "y": encCoord(keyB2.Y)}, // conflicting
				{"kid": "kid-c", "kty": "EC", "crv": "P-256", "x": encCoord(keyC.X), "y": encCoord(keyC.Y)},
				{"kid": "kid-c", "kty": "EC", "crv": "P-256", "x": encCoord(keyC.X), "y": encCoord(keyC.Y)}, // identical dup OK
				{"kid": "kid-off", "kty": "EC", "crv": "P-256", "x": encCoord(big.NewInt(1)), "y": encCoord(big.NewInt(1))},
				{"kid": "kid-wide", "kty": "EC", "crv": "P-256", "x": oversizedX, "y": encCoord(keyA.Y)},
				{"kid": "kid-enc", "kty": "EC", "crv": "P-256", "use": "enc", "x": encCoord(keyA.X), "y": encCoord(keyA.Y)},
			},
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer jwkSrv.Close()

	now := time.Unix(1750000100, 0).UTC()
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/123/global/backendServices/456",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: []byte("r285-dummy-iap-proxy-secret-0123"),
	})
	verifier.now = func() time.Time { return now }

	validClaims := func(extra map[string]any) map[string]any {
		c := map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/123/global/backendServices/456",
			"sub":   "accounts.google.com:100",
			"email": "admin@example.test",
			"iat":   now.Unix() - 5,
			"exp":   now.Unix() + 300,
		}
		for k, v := range extra {
			c[k] = v
		}
		return c
	}

	// kid-a and idempotent duplicate kid-c verify.
	tokA := makeR285SignedES256JWT(t, keyA, map[string]any{"alg": "ES256", "kid": "kid-a"}, validClaims(nil))
	if ident, err := verifier.VerifyToken(t.Context(), tokA, now); err != nil || ident.Email != "admin@example.test" {
		t.Fatalf("kid-a verify failed: ident=%+v err=%v", ident, err)
	}
	tokC := makeR285SignedES256JWT(t, keyC, map[string]any{"alg": "ES256", "kid": "kid-c"}, validClaims(nil))
	if _, err := verifier.VerifyToken(t.Context(), tokC, now); err != nil {
		t.Fatalf("idempotent kid-c verify failed: %v", err)
	}

	// Ambiguous kid-b must be rejected as unknown.
	tokB := makeR285SignedES256JWT(t, keyB1, map[string]any{"alg": "ES256", "kid": "kid-b"}, validClaims(nil))
	if _, err := verifier.VerifyToken(t.Context(), tokB, now); err != ErrIAPUnknownKey {
		t.Fatalf("ambiguous kid-b err = %v, want ErrIAPUnknownKey", err)
	}

	// Non-empty crit header rejected.
	tokCrit := makeR285SignedES256JWT(t, keyA, map[string]any{"alg": "ES256", "kid": "kid-a", "crit": []string{"exp"}}, validClaims(nil))
	if _, err := verifier.VerifyToken(t.Context(), tokCrit, now); err != ErrIAPInvalidToken {
		t.Fatalf("crit header err = %v, want ErrIAPInvalidToken", err)
	}

	// nbf >= exp rejected.
	tokNBF := makeR285SignedES256JWT(t, keyA, map[string]any{"alg": "ES256", "kid": "kid-a"}, validClaims(map[string]any{"nbf": now.Unix() + 300}))
	if _, err := verifier.VerifyToken(t.Context(), tokNBF, now); err != ErrIAPInvalidToken {
		t.Fatalf("nbf>=exp err = %v, want ErrIAPInvalidToken", err)
	}

	// Proxy attestation rejects leading-zero timestamp and uppercase hex MAC.
	secret := []byte("r285-dummy-iap-proxy-secret-0123")
	sig := SignProxyAssertion(secret, tokA, now)
	parts := strings.Split(sig, ".")
	if VerifyProxyAssertion(secret, tokA, "0"+parts[0]+"."+parts[1], now) {
		t.Fatal("leading-zero proxy timestamp must be rejected")
	}
	if VerifyProxyAssertion(secret, tokA, parts[0]+"."+strings.ToUpper(parts[1]), now) {
		t.Fatal("uppercase hex proxy MAC must be rejected")
	}
}

func TestAuthHardenR285SessionSignerUnicodeAndSubkeyIsolation(t *testing.T) {
	signer, err := NewSigner("r285-dummy-master-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	now := time.Unix(1750000200, 0).UTC()
	signer.now = func() time.Time { return now }

	// Distinct domain-separated subkeys.
	k1 := DeriveSubkey([]byte("master-r285"), subkeyLabelSessionHMAC)
	k2 := DeriveSubkey([]byte("master-r285"), subkeyLabelProxyHMAC)
	k3 := DeriveSubkey([]byte("master-r285"), subkeyLabelOAuthAESGCM)
	if len(k1) != 32 || string(k1) == string(k2) || string(k1) == string(k3) || string(k2) == string(k3) {
		t.Fatal("derived subkeys must be distinct 32-byte values")
	}

	// Non-ASCII foldings must not alias ASCII room codes or emails.
	if asciiToUpper("ab\u0131") == "ABI" {
		t.Fatal("asciiToUpper must not fold Turkish dotless i")
	}
	if asciiToLower("\u212a@example.test") == "k@example.test" {
		t.Fatal("asciiToLower must not fold Kelvin sign")
	}

	hostTok := signer.SignHostWithTTL("room1", 10*time.Second)
	if _, _, ok := signer.VerifyAt(hostTok, "ROOM1", now.Add(9*time.Second)); !ok {
		t.Fatal("token should be valid before expiry")
	}
	if _, _, ok := signer.VerifyAt(hostTok, "ROOM1", now.Add(10*time.Second)); ok {
		t.Fatal("token must be rejected exactly at exp")
	}
	if _, _, ok := signer.VerifyAt(hostTok, "room\u0131", now); ok {
		t.Fatal("non-ASCII room must not match ASCII room")
	}
	// Leading-zero exp rejected.
	tokParts := strings.Split(hostTok, "|")
	tampered := tokParts[0] + "|" + tokParts[1] + "|0" + tokParts[2] + "|" + tokParts[3]
	if _, _, ok := signer.VerifyAt(tampered, "ROOM1", now); ok {
		t.Fatal("leading-zero exp must be rejected")
	}
}

func TestAuthHardenR285ConcurrentOAuthRedirectIAPAndSignerRace(t *testing.T) {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	encCoord := func(v *big.Int) string {
		b := make([]byte, 32)
		v.FillBytes(b)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"kid": "race-kid", "kty": "EC", "crv": "P-256", "x": encCoord(priv.X), "y": encCoord(priv.Y)},
			},
		})
	}))
	defer jwkSrv.Close()

	now := time.Unix(1750000300, 0).UTC()
	secret := []byte("r285-concurrent-secret-bytes-012")
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r285",
		AdminEmails:       ParseAdminEmails("ops@example.test"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	verifier.now = func() time.Time { return now }
	oauth, _ := NewGoogleOAuth(GoogleOAuthConfig{ClientID: "id", ClientSecret: "sec", CookieKey: secret})
	signer, _ := NewSigner("r285-concurrent-signer")
	signer.now = func() time.Time { return now }

	jwt := makeR285SignedES256JWT(t, priv, map[string]any{"alg": "ES256", "kid": "race-kid"}, map[string]any{
		"iss":   iapIssuer,
		"aud":   "aud-r285",
		"sub":   "sub-r285",
		"email": "ops@example.test",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 600,
	})

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil)
				req.Host = "quiz.example.test"
				req.RemoteAddr = "127.0.0.1:4444"
				req.Header.Add("X-Forwarded-Host", "a.example.test")
				if i%2 == 0 {
					req.Header.Add("X-Forwarded-Host", "b.example.test")
				}
				_ = oauth.redirectURL(req)
				_, _ = oauth.ReadSession(req)

				sig := SignProxyAssertion(secret, jwt, now)
				if !VerifyProxyAssertion(secret, jwt, sig, now) {
					t.Errorf("VerifyProxyAssertion failed in goroutine %d", id)
				}
				vReq := httptest.NewRequest(http.MethodGet, "/host", nil)
				vReq.Header.Set(ProxyIAPAssertionHeader, jwt)
				vReq.Header.Set(ProxyAuthHeader, sig)
				if _, err := verifier.VerifyRequest(t.Context(), vReq); err != nil {
					t.Errorf("VerifyRequest failed in goroutine %d: %v", id, err)
				}

				ht := signer.SignHost("ROOM285")
				pt := signer.SignPlayer("ROOM285", fmt.Sprintf("p%d", id))
				if role, _, ok := signer.VerifyAt(ht, "room285", now); !ok || role != RoleHost {
					t.Errorf("VerifyAt host failed")
				}
				if role, _, ok := signer.VerifyAt(pt, "room285", now); !ok || role != RolePlayer {
					t.Errorf("VerifyAt player failed")
				}
			}
		}(g)
	}
	wg.Wait()
}
