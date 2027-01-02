package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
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

func r254SignES256JWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r254CoordB64(v *big.Int) string {
	buf := make([]byte, 32)
	v.FillBytes(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

func TestAuthHardenR254SessionSignerAndStrictJSONEdges(t *testing.T) {
	t.Run("ephemeral signer and TTL boundaries", func(t *testing.T) {
		s, err := NewSigner("")
		if err != nil {
			t.Fatalf("NewSigner empty: %v", err)
		}
		fixed := time.Unix(1_750_000_000, 0).UTC()
		s.now = func() time.Time { return fixed }

		hostTok := s.SignHostWithTTL("  ab23cd ", 0)
		if hostTok == "" {
			t.Fatal("expected non-empty host token for ttl=0 default")
		}
		if role, pid, ok := s.Verify(hostTok, "AB23CD"); !ok || role != RoleHost || pid != "" {
			t.Fatalf("Verify host default ttl = (%q, %q, %v), want (host, \"\", true)", role, pid, ok)
		}

		shortTok := s.SignPlayerWithTTL("ab23cd", "player-r254", 10*time.Second)
		if shortTok == "" {
			t.Fatal("expected non-empty player token")
		}
		// Exact expiration instant (exp == unixNow) must be rejected.
		s.now = func() time.Time { return fixed.Add(10 * time.Second) }
		if _, _, ok := s.Verify(shortTok, "AB23CD"); ok {
			t.Fatal("expected player token to fail at exact exp == unixNow boundary")
		}
		// One second prior must still succeed.
		s.now = func() time.Time { return fixed.Add(9 * time.Second) }
		if role, pid, ok := s.Verify(shortTok, "ab23cd"); !ok || role != RolePlayer || pid != "player-r254" {
			t.Fatalf("Verify player before exp = (%q, %q, %v)", role, pid, ok)
		}

		// Leading zeros in exp segment must be rejected even if numeric value matches.
		parts := strings.Split(shortTok, "|")
		parts[3] = "0" + parts[3]
		reSigned := strings.Join(parts[:4], "|")
		reSigned += "|" + s.macHex(reSigned)
		if _, _, ok := s.Verify(reSigned, "AB23CD"); ok {
			t.Fatal("expected leading-zero exp claim to be rejected")
		}

		// Non-ASCII foldings must not alias ASCII room codes.
		if _, _, ok := s.Verify(shortTok, "ab23cd\u017f"); ok {
			t.Fatal("expected non-ASCII room code to be rejected")
		}
		if got := asciiToUpper("ab\u0131\u017f\u00df"); got != "AB\u0131\u017f\u00df" {
			t.Fatalf("asciiToUpper folded non-ASCII: got %q", got)
		}
		if got := asciiToLower("AZ\u212a"); got != "az\u212a" {
			t.Fatalf("asciiToLower folded Kelvin sign: got %q", got)
		}

		// Nil receiver guards.
		var nilSigner *Signer
		if nilSigner.SignHost("AB23CD") != "" || nilSigner.SignPlayer("AB23CD", "p1") != "" {
			t.Fatal("expected empty token from nil Signer")
		}
		if _, _, ok := nilSigner.Verify(shortTok, "AB23CD"); ok {
			t.Fatal("expected Verify false on nil Signer")
		}
	})

	t.Run("decodeStrictJSONObject rejects malformed inputs", func(t *testing.T) {
		cases := []struct {
			name string
			raw  []byte
		}{
			{"invalid utf8", []byte{0xff, 0xfe}},
			{"array", []byte(`["a"]`)},
			{"string", []byte(`"hello"`)},
			{"empty", []byte(``)},
			{"duplicate key", []byte(`{"email":"a@example.com","email":"b@example.com"}`)},
			{"non-canonical key", []byte(`{"Email":"a@example.com","email_verified":true}`)},
			{"trailing data", []byte(`{"email":"a@example.com"} {}`)},
			{"unclosed object", []byte(`{"email":"a@example.com"`)},
			{"bad value", []byte(`{"email":}`)},
		}
		for _, tc := range cases {
			var dst map[string]any
			if err := decodeStrictJSONObject(tc.raw, oauthUserInfoCanonicalKeys, &dst); err == nil {
				t.Errorf("%s: expected error for %q", tc.name, tc.raw)
			}
		}
		var okDst struct {
			Email         string `json:"email"`
			EmailVerified bool   `json:"email_verified"`
		}
		if err := decodeStrictJSONObject([]byte(`{"email":"host@example.com","email_verified":true}`), oauthUserInfoCanonicalKeys, &okDst); err != nil {
			t.Fatalf("valid strict JSON failed: %v", err)
		}
		if okDst.Email != "host@example.com" || !okDst.EmailVerified {
			t.Fatalf("unexpected decoded object: %+v", okDst)
		}
	})
}

func TestAuthHardenR254IAPVerifyRequestProxySkewAndJWKEdges(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	now := time.Unix(1_760_000_000, 0).UTC()
	secret := []byte("r254-proxy-shared-secret-value")
	audience := "/projects/123456/global/backendServices/999"

	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          audience,
		AdminEmails:       map[string]struct{}{"host@example.com": {}, "bad\n@example.com": {}},
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }

	jwkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		altPriv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{
					"kid": "k-r254",
					"kty": "EC",
					"crv": "P-256",
					"use": "sig",
					"alg": "ES256",
					"x":   r254CoordB64(priv.X),
					"y":   r254CoordB64(priv.Y),
				},
				{
					"kid": "k-ambig",
					"kty": "EC",
					"crv": "P-256",
					"x":   r254CoordB64(priv.X),
					"y":   r254CoordB64(priv.Y),
				},
				{
					"kid": "k-ambig",
					"kty": "EC",
					"crv": "P-256",
					"x":   r254CoordB64(altPriv.X),
					"y":   r254CoordB64(altPriv.Y),
				},
			},
		})
	}))
	defer jwkServer.Close()
	v.cfg.JWKURL = jwkServer.URL
	v.httpClient = jwkServer.Client()

	makeJWT := func(kid, email string, iat, nbf, exp int64) string {
		claims := map[string]any{
			"iss":   iapIssuer,
			"aud":   audience,
			"sub":   "sub-r254",
			"email": email,
			"iat":   iat,
			"exp":   exp,
		}
		if nbf != 0 {
			claims["nbf"] = nbf
		}
		return r254SignES256JWT(t, priv, map[string]any{"alg": "ES256", "kid": kid}, claims)
	}

	validJWT := makeJWT("k-r254", "HOST@EXAMPLE.COM", now.Unix()-10, now.Unix()+30, now.Unix()+300)

	// Exact +60s proxy skew succeeds; +61s fails.
	sigAt60 := SignProxyAssertion(secret, validJWT, now.Add(60*time.Second))
	reqOK := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOK.Header.Set(ProxyIAPAssertionHeader, validJWT)
	reqOK.Header.Set(ProxyAuthHeader, sigAt60)
	ident, err := v.VerifyRequest(context.Background(), reqOK)
	if err != nil || ident == nil || ident.Email != "host@example.com" || !ident.IsAdmin {
		t.Fatalf("VerifyRequest at +60s skew = (%+v, %v), want host@example.com admin", ident, err)
	}

	sigAt61 := SignProxyAssertion(secret, validJWT, now.Add(61*time.Second))
	reqLate := httptest.NewRequest(http.MethodGet, "/", nil)
	reqLate.Header.Set(ProxyIAPAssertionHeader, validJWT)
	reqLate.Header.Set(ProxyAuthHeader, sigAt61)
	if _, err := v.VerifyRequest(context.Background(), reqLate); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("VerifyRequest at +61s skew = %v, want ErrIAPInvalidProxyAuth", err)
	}

	// Uppercase hex MAC must fail.
	parts := strings.Split(sigAt60, ".")
	if VerifyProxyAssertion(secret, validJWT, parts[0]+"."+strings.ToUpper(parts[1]), now) {
		t.Fatal("expected uppercase hex proxy MAC to be rejected")
	}

	// Duplicate direct IAP headers fail closed.
	reqDup := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDup.Header.Add(IAPAssertionHeader, validJWT)
	reqDup.Header.Add(IAPAssertionHeader, validJWT)
	if _, err := v.VerifyRequest(context.Background(), reqDup); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("duplicate IAP header = %v, want ErrIAPInvalidToken", err)
	}

	// Proxy header with duplicate auth header fails closed.
	reqDupProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDupProxy.Header.Set(ProxyIAPAssertionHeader, validJWT)
	reqDupProxy.Header.Add(ProxyAuthHeader, sigAt60)
	reqDupProxy.Header.Add(ProxyAuthHeader, sigAt60)
	if _, err := v.VerifyRequest(context.Background(), reqDupProxy); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("duplicate proxy auth header = %v, want ErrIAPInvalidProxyAuth", err)
	}

	// nbf boundaries.
	if _, err := v.VerifyToken(context.Background(), makeJWT("k-r254", "host@example.com", now.Unix()-10, now.Unix()+31, now.Unix()+300), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nbf +31s = %v, want ErrIAPInvalidToken", err)
	}
	if _, err := v.VerifyToken(context.Background(), makeJWT("k-r254", "host@example.com", now.Unix()-10, now.Unix()+300, now.Unix()+300), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nbf == exp = %v, want ErrIAPInvalidToken", err)
	}
	if _, err := v.VerifyToken(context.Background(), makeJWT("k-r254", "host@example.com", now.Unix()-10, -1, now.Unix()+300), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("negative nbf = %v, want ErrIAPInvalidToken", err)
	}

	// Ambiguous kid must be absent and return ErrIAPUnknownKey (within cooldown).
	if _, err := v.VerifyToken(context.Background(), makeJWT("k-ambig", "host@example.com", now.Unix()-10, 0, now.Unix()+300), now); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("ambiguous kid = %v, want ErrIAPUnknownKey", err)
	}

	// Kelvin sign must not alias ASCII 'k' in allowlist, and bad\n email was stripped.
	if v.IsAllowedEmail("\u212a@example.com") || v.IsAllowedEmail("bad\n@example.com") {
		t.Fatal("unexpected allowlist match for non-ASCII or control-char email")
	}

	// Skew overflow guards.
	if isExpiredWithSkew(10, math.MinInt64+5, 30) {
		t.Fatal("expected isExpiredWithSkew false on MinInt64 overflow boundary")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64-5, 30) {
		t.Fatal("expected isFutureWithSkew false on MaxInt64 overflow boundary")
	}

	// Concurrent VerifyToken calls share cached JWK without races.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := v.VerifyToken(context.Background(), validJWT, now); err != nil {
					t.Errorf("concurrent VerifyToken: %v", err)
				}
			}
		}()
	}
	wg.Wait()

	// Sanity check HMAC signing helper is deterministic and matches VerifyProxyAssertion.
	tsStr := "1760000000"
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	mac := hmac.New(sha256.New, proxyKey)
	_, _ = mac.Write([]byte(proxyAssertionMessage(tsStr, validJWT)))
	manual := tsStr + "." + hex.EncodeToString(mac.Sum(nil))
	if !VerifyProxyAssertion(secret, validJWT, manual, now) {
		t.Fatal("manual proxy assertion did not verify")
	}
}

func TestAuthHardenR254GoogleOAuthFlowStateAndHelperEdges(t *testing.T) {
	now := time.Unix(1_770_000_000, 0).UTC()
	var revokeCalls atomic.Int32
	var tokenExpiresIn atomic.Int64
	tokenExpiresIn.Store(maxOAuthSessionTTL + 500)
	var idTokenNonce atomic.Value
	idTokenNonce.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tok := map[string]any{
				"access_token": "dummy-oauth-access-token-r254",
				"expires_in":   tokenExpiresIn.Load(),
				"token_type":   "Bearer",
			}
			if n, _ := idTokenNonce.Load().(string); n != "" {
				hb := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
				cb, _ := json.Marshal(map[string]any{"nonce": n})
				tok["id_token"] = hb + "." + base64.RawURLEncoding.EncodeToString(cb) + ".sig"
			}
			_ = json.NewEncoder(w).Encode(tok)
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "HOST@EXAMPLE.COM",
				"email_verified": true,
			})
		case "/revoke":
			revokeCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Blank URLs fall back to defaults and ephemeral cookie key works.
	defaultOAuth, err := NewGoogleOAuth(GoogleOAuthConfig{ClientID: " ", ClientSecret: "dummy"})
	if err != nil {
		t.Fatalf("NewGoogleOAuth defaults: %v", err)
	}
	if defaultOAuth.Configured() {
		t.Fatal("expected Configured() == false with blank ClientID")
	}

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id",
		ClientSecret: "dummy-client-secret",
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo",
		RevokeURL:    srv.URL + "/revoke",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.httpClient = srv.Client()
	g.now = func() time.Time { return now }

	// Invalid AuthURL rejected in HandleStart.
	badAuth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-client-id",
		ClientSecret: "dummy-client-secret",
		AuthURL:      "https://user:pass@example.test/auth",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth badAuth: %v", err)
	}
	rrBad := httptest.NewRecorder()
	badAuth.HandleStart(nil)(rrBad, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
	if rrBad.Code != http.StatusInternalServerError {
		t.Fatalf("HandleStart bad AuthURL status = %d, want 500", rrBad.Code)
	}

	startFlow := func(returnTo string) (*http.Cookie, string) {
		t.Helper()
		rr := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/start?return_to="+url.QueryEscape(returnTo), nil)
		g.HandleStart(nil)(rr, req)
		if rr.Code != http.StatusFound {
			t.Fatalf("HandleStart status = %d, want 302", rr.Code)
		}
		var stateCookie *http.Cookie
		for _, c := range rr.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil {
			t.Fatal("missing state cookie")
		}
		loc, err := url.Parse(rr.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse location: %v", err)
		}
		return stateCookie, loc.Query().Get("state")
	}

	// Duplicate state query param rejected.
	sc, state := startFlow("/host")
	rrDupState := httptest.NewRecorder()
	reqDupState := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&state=other&code=abc", nil)
	reqDupState.AddCookie(sc)
	g.HandleCallback(nil)(rrDupState, reqDupState)
	if !strings.Contains(rrDupState.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("dup state location = %q, want state_mismatch", rrDupState.Header().Get("Location"))
	}

	// Duplicate code query param rejected.
	sc, state = startFlow("/host")
	rrDupCode := httptest.NewRecorder()
	reqDupCode := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&code=a&code=b", nil)
	reqDupCode.AddCookie(sc)
	g.HandleCallback(nil)(rrDupCode, reqDupCode)
	if !strings.Contains(rrDupCode.Header().Get("Location"), "oauth_error=invalid_code") {
		t.Fatalf("dup code location = %q, want invalid_code", rrDupCode.Header().Get("Location"))
	}

	// Exact ExpiresAt == now triggers state_expired.
	sc, state = startFlow("https://evil.example/phish")
	g.now = func() time.Time { return now.Add(oauthStateTTL) }
	rrExp := httptest.NewRecorder()
	reqExp := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&code=abc", nil)
	reqExp.AddCookie(sc)
	g.HandleCallback(nil)(rrExp, reqExp)
	if loc := rrExp.Header().Get("Location"); loc != "/?oauth_error=state_expired" {
		t.Fatalf("expired state location = %q, want /?oauth_error=state_expired", loc)
	}
	g.now = func() time.Time { return now }

	// Nonce mismatch revokes token best-effort and redirects with nonce_mismatch.
	idTokenNonce.Store("wrong-nonce")
	sc, state = startFlow("/host")
	rrNonce := httptest.NewRecorder()
	reqNonce := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&code=abc", nil)
	reqNonce.AddCookie(sc)
	g.HandleCallback(nil)(rrNonce, reqNonce)
	if !strings.Contains(rrNonce.Header().Get("Location"), "oauth_error=nonce_mismatch") {
		t.Fatalf("nonce mismatch location = %q", rrNonce.Header().Get("Location"))
	}
	if revokeCalls.Load() != 1 {
		t.Fatalf("expected 1 revoke call on nonce mismatch, got %d", revokeCalls.Load())
	}

	// Happy path with expires_in > maxOAuthSessionTTL clamps cookie MaxAge.
	idTokenNonce.Store("")
	sc, state = startFlow("/host")
	rrOK := httptest.NewRecorder()
	reqOK := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+state+"&code=abc", nil)
	reqOK.AddCookie(sc)
	g.HandleCallback(nil)(rrOK, reqOK)
	if loc := rrOK.Header().Get("Location"); loc != "/host?oauth=connected" {
		t.Fatalf("happy callback location = %q, want /host?oauth=connected", loc)
	}
	var sessCookie *http.Cookie
	for _, c := range rrOK.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || sessCookie.MaxAge != maxOAuthSessionTTL {
		t.Fatalf("session cookie = %+v, want MaxAge=%d", sessCookie, maxOAuthSessionTTL)
	}

	// Disconnect with wrong-AAD cookie (state cookie placed in session slot) clears cookie without revoking.
	beforeRevoke := revokeCalls.Load()
	rrDiscBad := httptest.NewRecorder()
	reqDiscBad := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	reqDiscBad.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sc.Value})
	g.HandleDisconnect()(rrDiscBad, reqDiscBad)
	if rrDiscBad.Code != http.StatusOK || revokeCalls.Load() != beforeRevoke {
		t.Fatalf("disconnect wrong AAD code=%d revokes=%d (before=%d)", rrDiscBad.Code, revokeCalls.Load(), beforeRevoke)
	}

	// sanitizeHostHeader edge cases.
	hostCases := []struct {
		in   string
		want string
	}{
		{"[::1]:8080", "[::1]:8080"},
		{"example.test:8080, proxy.test", "example.test:8080"},
		{"example.test:0", ""},
		{"example.test:65536", ""},
		{"example.test:080", ""},
		{"example.test:", ""},
		{"example.test/evil", ""},
		{"example.test\r\nX: 1", ""},
	}
	for _, tc := range hostCases {
		if got := sanitizeHostHeader(tc.in); got != tc.want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Concurrent ReadSession + HandleStart race safety.
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				rr := httptest.NewRecorder()
				g.HandleStart(nil)(rr, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.AddCookie(sessCookie)
				if _, ok := g.ReadSession(req); !ok {
					t.Errorf("concurrent ReadSession returned false")
				}
			}
		}()
	}
	wg.Wait()
}
