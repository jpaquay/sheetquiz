package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func r261SignJWT(t *testing.T, priv *ecdsa.PrivateKey, headerJSON, claimsJSON string) string {
	t.Helper()
	hEnc := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	cEnc := base64.RawURLEncoding.EncodeToString([]byte(claimsJSON))
	signingInput := hEnc + "." + cEnc
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR261StrictJSONUnicodeEscapeAndSignerEdges(t *testing.T) {
	t.Parallel()

	badJSON := [][]byte{
		[]byte(`{"email":"a@example.test","\u0065mail":"b@example.test"}`),
		[]byte(`{"email":"a@example.test"} trailing`),
		[]byte(`[]`),
		[]byte(`null`),
		[]byte(`"str"`),
		{0x7b, 0x22, 0xff, 0x22, 0x3a, 0x31, 0x7d},
		[]byte(`{"EMAIL":"a@example.test"}`),
	}
	for _, raw := range badJSON {
		var dst map[string]any
		if err := decodeStrictJSONObject(raw, []string{"email"}, &dst); err == nil {
			t.Errorf("decodeStrictJSONObject(%q) unexpectedly succeeded", raw)
		}
	}

	var nilSigner *Signer
	if nilSigner.SignHost("AB23CD") != "" || nilSigner.SignPlayer("AB23CD", "p1") != "" || nilSigner.KeyMaterial() != nil {
		t.Fatal("nil Signer must return empty values")
	}
	if _, _, ok := nilSigner.Verify("h|AB23CD|1|aa", "AB23CD"); ok {
		t.Fatal("nil Signer.Verify must return false")
	}

	signer, err := NewSigner("r261-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	signer.now = func() time.Time { return now }

	// KeyMaterial must be domain-separated from session HMAC subkey.
	if bytes.Equal(signer.KeyMaterial(), signer.sessionKey) {
		t.Fatal("KeyMaterial must differ from session HMAC subkey")
	}

	// ttl <= 0 defaults to DefaultSessionTTL (24h).
	tokDefault := signer.SignHostWithTTL("room", 0)
	if _, _, ok := signer.VerifyAt(tokDefault, "ROOM", now.Add(DefaultSessionTTL-time.Second)); !ok {
		t.Fatal("expected default-TTL token valid 1s before expiry")
	}
	if _, _, ok := signer.VerifyAt(tokDefault, "ROOM", now.Add(DefaultSessionTTL)); ok {
		t.Fatal("expected default-TTL token rejected at exact expiry")
	}

	// Exact 1s TTL boundary + uppercase MAC rejection + invalid token chars.
	tok1s := signer.SignPlayerWithTTL("ab23", "player-1", time.Second)
	if role, pid, ok := signer.VerifyAt(tok1s, "AB23", now); !ok || role != RolePlayer || pid != "player-1" {
		t.Fatalf("expected valid player token, got (%s, %s, %v)", role, pid, ok)
	}
	if _, _, ok := signer.VerifyAt(tok1s, "AB23", now.Add(time.Second)); ok {
		t.Fatal("expected player token expired at exp == unixNow")
	}
	parts := strings.Split(tok1s, "|")
	parts[4] = strings.ToUpper(parts[4])
	if _, _, ok := signer.VerifyAt(strings.Join(parts, "|"), "AB23", now); ok {
		t.Fatal("expected uppercase hex MAC rejected")
	}
	for _, bad := range []string{"bad|room", "bad room", "bad\u200broom", "bad\nroom"} {
		if signer.SignHost(bad) != "" || signer.SignPlayer("AB23", bad) != "" {
			t.Errorf("expected invalid token chars %q rejected", bad)
		}
	}
	// Oversized token rejected.
	if _, _, ok := signer.VerifyAt(strings.Repeat("x", maxSessionTokenLen+1), "AB23", now); ok {
		t.Fatal("expected oversized token rejected")
	}

	// IsHTTPS checks: TLS, untrusted RemoteAddr, trusted loopback/CGNAT proxies.
	if IsHTTPS(nil) {
		t.Fatal("IsHTTPS(nil) must be false")
	}
	tlsReq := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	if !IsHTTPS(tlsReq) {
		t.Fatal("IsHTTPS with TLS must be true")
	}
	untrusted := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	untrusted.RemoteAddr = "198.51.100.10:12345"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(untrusted) {
		t.Fatal("IsHTTPS must ignore X-Forwarded-Proto from untrusted public IP")
	}
	trusted := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	trusted.RemoteAddr = "100.64.0.10:8080"
	trusted.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(trusted) {
		t.Fatal("IsHTTPS must trust first X-Forwarded-Proto from CGNAT proxy")
	}
}

func TestAuthHardenR261OAuthRedirectPrecedenceCookieAADAndRevokeEdges(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:      "client-r261",
		ClientSecret:  "secret-r261",
		PublicBaseURL: "https://quiz.example.test///",
		CookieKey:     []byte("r261-oauth-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	// PublicBaseURL trims trailing slashes.
	req := httptest.NewRequest(http.MethodGet, "http://other.example.test/start", nil)
	if got := oauth.redirectURL(req); got != "https://quiz.example.test/api/oauth/google/callback" {
		t.Fatalf("PublicBaseURL redirectURL = %q", got)
	}
	// Explicit RedirectURL wins over PublicBaseURL.
	oauthExplicit, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:      "client-r261",
		ClientSecret:  "secret-r261",
		RedirectURL:   "https://explicit.example.test/cb",
		PublicBaseURL: "https://quiz.example.test",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth explicit: %v", err)
	}
	if got := oauthExplicit.redirectURL(req); got != "https://explicit.example.test/cb" {
		t.Fatalf("explicit RedirectURL = %q", got)
	}

	// Cross-AAD swap must fail closed.
	sealedState, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "tok-swap",
		ExpiresAt:   now.Unix() + 120,
	}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	swapReq := httptest.NewRequest(http.MethodGet, "/", nil)
	swapReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedState})
	if _, ok := oauth.ReadSession(swapReq); ok {
		t.Fatal("expected state-AAD ciphertext rejected as session cookie")
	}

	// ReadSession exact unixNow+30 boundary and malformed fields.
	sessionCases := []struct {
		name string
		sess GoogleOAuthSession
		want bool
	}{
		{"exp at +30 rejected", GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok", ExpiresAt: now.Unix() + 30}, false},
		{"exp at +31 accepted", GoogleOAuthSession{Email: "host@example.test", AccessToken: "tok", ExpiresAt: now.Unix() + 31}, true},
		{"double at email rejected", GoogleOAuthSession{Email: "a@b@c", AccessToken: "tok", ExpiresAt: now.Unix() + 120}, false},
		{"missing domain rejected", GoogleOAuthSession{Email: "a@", AccessToken: "tok", ExpiresAt: now.Unix() + 120}, false},
		{"leading space email rejected", GoogleOAuthSession{Email: " a@b.test", AccessToken: "tok", ExpiresAt: now.Unix() + 120}, false},
		{"whitespace token rejected", GoogleOAuthSession{Email: "host@example.test", AccessToken: "bad tok", ExpiresAt: now.Unix() + 120}, false},
		{"oversized token rejected", GoogleOAuthSession{Email: "host@example.test", AccessToken: strings.Repeat("t", maxOAuthAccessTokenLen+1), ExpiresAt: now.Unix() + 120}, false},
	}
	for _, tc := range sessionCases {
		sealed, err := oauth.sealJSONWithAAD(tc.sess, oauthAADSession)
		if err != nil {
			t.Fatalf("%s seal: %v", tc.name, err)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
		if _, ok := oauth.ReadSession(r); ok != tc.want {
			t.Errorf("%s: ok=%v, want %v", tc.name, ok, tc.want)
		}
	}

	// HandleCallback: duplicate state, expired state, unsafe error param sanitized.
	startState := func(exp int64, st string) *http.Cookie {
		t.Helper()
		sealed, err := oauth.sealJSONWithAAD(oauthStatePayload{
			State:        st,
			CodeVerifier: "verifier-r261",
			ReturnTo:     "/host",
			ExpiresAt:    exp,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		return &http.Cookie{Name: oauthStateCookieName, Value: sealed}
	}
	cbDup := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=s1&state=s1&code=c1", nil)
	cbDup.AddCookie(startState(now.Unix()+60, "s1"))
	recDup := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recDup, cbDup)
	if !strings.Contains(recDup.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("expected state_mismatch on duplicate state, got %q", recDup.Header().Get("Location"))
	}

	cbExp := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=s2&code=c1", nil)
	cbExp.AddCookie(startState(now.Unix(), "s2"))
	recExp := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recExp, cbExp)
	if !strings.Contains(recExp.Header().Get("Location"), "oauth_error=state_expired") {
		t.Fatalf("expected state_expired, got %q", recExp.Header().Get("Location"))
	}

	cbErr := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=s3&error="+url.QueryEscape("bad<script>"), nil)
	cbErr.AddCookie(startState(now.Unix()+60, "s3"))
	recErr := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recErr, cbErr)
	if !strings.Contains(recErr.Header().Get("Location"), "oauth_error=oauth_error") {
		t.Fatalf("expected sanitized oauth_error, got %q", recErr.Header().Get("Location"))
	}

	// HandleDisconnect clears cookie even on corrupted ciphertext without revoking.
	revoked := false
	oauth.cfg.RevokeURL = "http://127.0.0.1:1/revoke"
	oauth.httpClient = &http.Client{Transport: r261AuthRTFunc(func(*http.Request) (*http.Response, error) {
		revoked = true
		return nil, nil
	})}
	discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "not-valid-base64!!!"})
	discRec := httptest.NewRecorder()
	oauth.HandleDisconnect().ServeHTTP(discRec, discReq)
	if revoked {
		t.Fatal("must not call revoke endpoint on corrupted cookie")
	}
	if discRec.Code != http.StatusOK || len(discRec.Result().Cookies()) == 0 || discRec.Result().Cookies()[0].MaxAge != -1 {
		t.Fatalf("expected disconnect to clear cookie with MaxAge=-1, got code=%d cookies=%v", discRec.Code, discRec.Result().Cookies())
	}
}

type r261AuthRTFunc func(*http.Request) (*http.Response, error)

func (fn r261AuthRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestAuthHardenR261IAPAmbiguousJWKOnCurveAndConcurrentRace(t *testing.T) {
	t.Parallel()

	priv1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 1: %v", err)
	}
	priv2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey 2: %v", err)
	}
	encCoord := func(v []byte) string {
		return base64.RawURLEncoding.EncodeToString(v)
	}
	jwkBody, err := json.Marshal(map[string]any{
		"keys": []map[string]string{
			// Ambiguous kid with two different keys -> must be discarded.
			{"kid": "dup-bad", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(priv1.X.FillBytes(make([]byte, 32))), "y": encCoord(priv1.Y.FillBytes(make([]byte, 32)))},
			{"kid": "dup-bad", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(priv2.X.FillBytes(make([]byte, 32))), "y": encCoord(priv2.Y.FillBytes(make([]byte, 32)))},
			// Duplicate kid with identical coordinates -> must remain valid.
			{"kid": "dup-ok", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(priv1.X.FillBytes(make([]byte, 32))), "y": encCoord(priv1.Y.FillBytes(make([]byte, 32)))},
			{"kid": "dup-ok", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(priv1.X.FillBytes(make([]byte, 32))), "y": encCoord(priv1.Y.FillBytes(make([]byte, 32)))},
			// Off-curve point and wrong use/alg/crv -> ignored.
			{"kid": "off-curve", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": encCoord(make([]byte, 32)), "y": encCoord(make([]byte, 32))},
			{"kid": "enc-use", "kty": "EC", "crv": "P-256", "use": "enc", "alg": "ES256", "x": encCoord(priv1.X.FillBytes(make([]byte, 32))), "y": encCoord(priv1.Y.FillBytes(make([]byte, 32)))},
			{"kid": "rs-alg", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "RS256", "x": encCoord(priv1.X.FillBytes(make([]byte, 32))), "y": encCoord(priv1.Y.FillBytes(make([]byte, 32)))},
		},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	now := time.Unix(1_700_000_000, 0).UTC()
	aud := "/projects/42/global/backendServices/7"
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          aud,
		AdminEmails:       ParseAdminEmails("ADMIN@EXAMPLE.TEST, bad\u200b@example.test,  "),
		ProxySharedSecret: []byte("r261-iap-proxy-secret"),
		JWKURL:            "https://jwks.example.test/keys",
	})
	verifier.now = func() time.Time { return now }
	verifier.httpClient = &http.Client{Transport: r261AuthRTFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       http.NoBody,
			Request:    req,
		}, nil
	})}
	// Empty body fails without clobbering state; next serve full JWK set.
	if err := verifier.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error for empty JWK response body")
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwkBody)
	}))
	defer jwkSrv.Close()
	verifier.cfg.JWKURL = jwkSrv.URL
	verifier.httpClient = jwkSrv.Client()
	if err := verifier.fetchAndStoreKeys(context.Background()); err != nil {
		t.Fatalf("fetchAndStoreKeys: %v", err)
	}
	verifier.mu.RLock()
	_, hasBad := verifier.keys["dup-bad"]
	_, hasOK := verifier.keys["dup-ok"]
	_, hasOff := verifier.keys["off-curve"]
	_, hasEnc := verifier.keys["enc-use"]
	_, hasRS := verifier.keys["rs-alg"]
	verifier.mu.RUnlock()
	if hasBad || !hasOK || hasOff || hasEnc || hasRS {
		t.Fatalf("unexpected parsed JWK set: bad=%v ok=%v off=%v enc=%v rs=%v", hasBad, hasOK, hasOff, hasEnc, hasRS)
	}

	// Kelvin sign U+212A must NOT alias ASCII 'k' in ParseAdminEmails.
	admins := ParseAdminEmails("ok@example.test")
	if _, aliased := admins["o\u212a@example.test"]; aliased {
		t.Fatal("Kelvin sign must not alias ASCII 'k'")
	}
	if !verifier.IsAllowedEmail("admin@example.test") || verifier.IsAllowedEmail("bad\u200b@example.test") {
		t.Fatal("unexpected ParseAdminEmails allowlist behavior")
	}

	// Concurrent verification (direct + proxied) and signer/OAuth operations under -race.
	validJWT := r261SignJWT(
		t,
		priv1,
		`{"alg":"ES256","kid":"dup-ok"}`,
		fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u-r261","email":"ADMIN@EXAMPLE.TEST","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+120),
	)
	proxySig := SignProxyAssertion([]byte("r261-iap-proxy-secret"), validJWT, now)
	signer, err := NewSigner("r261-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "c-r261",
		ClientSecret: "s-r261",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 15 {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				if i%2 == 0 {
					req.Header.Set(IAPAssertionHeader, validJWT)
				} else {
					req.Header.Set(ProxyIAPAssertionHeader, validJWT)
					req.Header.Set(ProxyAuthHeader, proxySig)
				}
				if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("VerifyRequest: %v", err)
				}
				tok := signer.SignPlayerWithTTL("ab23", fmt.Sprintf("p-%d-%d", id, i), time.Minute)
				if _, _, ok := signer.VerifyAt(tok, "AB23", now); !ok {
					t.Errorf("VerifyAt failed")
				}
				sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
					Email:       "host@example.test",
					AccessToken: fmt.Sprintf("tok-%d-%d", id, i),
					ExpiresAt:   now.Unix() + 120,
				}, oauthAADSession)
				if err != nil {
					t.Errorf("sealJSONWithAAD: %v", err)
					continue
				}
				oReq := httptest.NewRequest(http.MethodGet, "/", nil)
				oReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if _, ok := oauth.ReadSession(oReq); !ok {
					t.Errorf("ReadSession failed")
				}
			}
		}(g)
	}
	wg.Wait()
}
