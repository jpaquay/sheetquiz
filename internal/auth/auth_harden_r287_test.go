package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

func r287MakeIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, kid, aud, email, sub string, now time.Time) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	payBytes, _ := json.Marshal(map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   sub,
		"email": email,
		"iat":   now.Unix(),
		"exp":   now.Add(5 * time.Minute).Unix(),
	})
	unsigned := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR287OAuthCallbackDuplicateErrorAndParamGuards(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	var revoked atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte(`{"access_token":"tok-r287-cb","expires_in":3600,"token_type":"Bearer"}`))
		case "/userinfo":
			_, _ = w.Write([]byte(`{"email":"other@example.com","email_verified":true}`))
		case "/revoke":
			revoked.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthSrv.Close()

	mgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r287",
		ClientSecret: "secret-r287",
		RedirectURL:  "https://quiz.example.com/api/oauth/google/callback",
		AuthURL:      "https://auth.example.com/o/oauth2/v2/auth",
		TokenURL:     oauthSrv.URL + "/token",
		UserInfoURL:  oauthSrv.URL + "/userinfo",
		RevokeURL:    oauthSrv.URL + "/revoke",
		CookieKey:    []byte("r287-cookie-master-key-012345678"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	mgr.now = func() time.Time { return now }

	sealState := func(expectedEmail string) string {
		s, err := mgr.sealJSONWithAAD(oauthStatePayload{
			State:         "st-r287",
			Nonce:         "nc-r287",
			CodeVerifier:  "ver-r287",
			ExpectedEmail: expectedEmail,
			ReturnTo:      "/host",
			ExpiresAt:     now.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		return s
	}

	callCB := func(iap *IAPVerifier, iapReqHeaders http.Header, query, state string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?"+query, nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: state})
		for k, vals := range iapReqHeaders {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		rec := httptest.NewRecorder()
		mgr.HandleCallback(iap).ServeHTTP(rec, req)
		return rec
	}

	// Regression: duplicate error params must redirect to sanitized oauth_error=oauth_error.
	st := sealState("")
	rec := callCB(nil, nil, "state=st-r287&error=access_denied&error=extra", st)
	if loc := rec.Header().Get("Location"); loc != "/host?oauth_error=oauth_error" {
		t.Fatalf("duplicate error param redirect = %q, want /host?oauth_error=oauth_error", loc)
	}

	// Whitespace-only error param falls through to missing_code.
	recWS := callCB(nil, nil, "state=st-r287&error=%20", st)
	if loc := recWS.Header().Get("Location"); loc != "/host?oauth_error=missing_code" {
		t.Fatalf("whitespace error param redirect = %q, want /host?oauth_error=missing_code", loc)
	}

	// Oversized (>64 char) error param is sanitized to oauth_error.
	recLong := callCB(nil, nil, "state=st-r287&error="+strings.Repeat("e", 65), st)
	if loc := recLong.Header().Get("Location"); loc != "/host?oauth_error=oauth_error" {
		t.Fatalf("long error param redirect = %q, want /host?oauth_error=oauth_error", loc)
	}

	// HandleCallback with IAP required rejects userinfo email outside allowlist & != IAP identity and revokes token.
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r287",
		AdminEmails: ParseAdminEmails("admin@example.com"),
	})
	iap.now = func() time.Time { return now }
	iap.keys["k1"] = &priv.PublicKey
	iap.fetchedAt = now

	hdr := http.Header{}
	hdr.Set(IAPAssertionHeader, r287MakeIAPJWT(t, priv, "k1", "/projects/1/apps/r287", "admin@example.com", "sub-1", now))
	recUnauth := callCB(iap, hdr, "state=st-r287&code=code-1", sealState("admin@example.com"))
	if loc := recUnauth.Header().Get("Location"); loc != "/host?oauth_error=unauthorized_email" {
		t.Fatalf("unauthorized userinfo redirect = %q, want /host?oauth_error=unauthorized_email", loc)
	}
	if revoked.Load() != 1 {
		t.Fatalf("expected best-effort revocation count 1, got %d", revoked.Load())
	}

	// HandleStart sets prompt=select_account without IAP, login_hint with IAP.
	startNoIAP := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
	startRec1 := httptest.NewRecorder()
	mgr.HandleStart(nil).ServeHTTP(startRec1, startNoIAP)
	u1, _ := url.Parse(startRec1.Header().Get("Location"))
	if u1.Query().Get("prompt") != "select_account" || u1.Query().Get("login_hint") != "" {
		t.Fatalf("HandleStart without IAP query = %v", u1.Query())
	}

	startIAP := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
	startIAP.Header = hdr.Clone()
	startRec2 := httptest.NewRecorder()
	mgr.HandleStart(iap).ServeHTTP(startRec2, startIAP)
	u2, _ := url.Parse(startRec2.Header().Get("Location"))
	if u2.Query().Get("login_hint") != "admin@example.com" || u2.Query().Get("prompt") != "" {
		t.Fatalf("HandleStart with IAP query = %v", u2.Query())
	}
}

func TestAuthHardenR287OAuthRedirectHostBoundsAndInvalidURLs(t *testing.T) {
	mgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r287",
		ClientSecret: "secret-r287",
		AuthURL:      "https://user:pass@auth.example.com/authorize",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}

	// AuthURL with userinfo rejected.
	reqBadAuth := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/start", nil)
	recBadAuth := httptest.NewRecorder()
	mgr.HandleStart(nil).ServeHTTP(recBadAuth, reqBadAuth)
	if recBadAuth.Code != http.StatusInternalServerError {
		t.Fatalf("AuthURL with userinfo status = %d, want 500", recBadAuth.Code)
	}

	// Host header and X-Forwarded-Host edge cases.
	for _, tc := range []struct {
		name       string
		remoteAddr string
		host       string
		fwdHost    string
		want       string
	}{
		{"leading_comma_ignored", "127.0.0.1:443", "quiz.example.com", ", evil.example.com", "http://quiz.example.com/api/oauth/google/callback"},
		{"port_zero_ignored", "127.0.0.1:443", "quiz.example.com", "evil.example.com:0", "http://quiz.example.com/api/oauth/google/callback"},
		{"port_65536_ignored", "127.0.0.1:443", "quiz.example.com", "evil.example.com:65536", "http://quiz.example.com/api/oauth/google/callback"},
		{"leading_zero_port_ignored", "127.0.0.1:443", "quiz.example.com", "evil.example.com:0443", "http://quiz.example.com/api/oauth/google/callback"},
		{"untrusted_remote_ignores_fwd", "198.51.100.10:1234", "quiz.example.com", "other.example.com", "http://quiz.example.com/api/oauth/google/callback"},
		{"ipv6_with_port_allowed", "127.0.0.1:443", "quiz.example.com", "[::1]:8443", "http://[::1]:8443/api/oauth/google/callback"},
		{"trailing_dot_fqdn_allowed", "127.0.0.1:443", "quiz.example.com.", "", "http://quiz.example.com./api/oauth/google/callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/x", nil)
			req.Host = tc.host
			req.RemoteAddr = tc.remoteAddr
			if tc.fwdHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.fwdHost)
			}
			if got := mgr.redirectURL(req); got != tc.want {
				t.Fatalf("redirectURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAuthHardenR287IAPFetchBadURLAndProxyAssertionBounds(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	secret := []byte("r287-proxy-secret-material-012345")
	tok := "hdr.pay.sig"
	sigNow := SignProxyAssertion(secret, tok, now)
	if !VerifyProxyAssertion(secret, tok, sigNow, now.Add(60*time.Second)) {
		t.Fatal("expected exact +60s skew to be accepted")
	}
	if !VerifyProxyAssertion(secret, tok, sigNow, now.Add(-60*time.Second)) {
		t.Fatal("expected exact -60s skew to be accepted")
	}
	if VerifyProxyAssertion(secret, tok, sigNow, now.Add(61*time.Second)) {
		t.Fatal("expected +61s skew to be rejected")
	}
	if VerifyProxyAssertion(secret, tok, sigNow, now.Add(-61*time.Second)) {
		t.Fatal("expected -61s skew to be rejected")
	}
	if VerifyProxyAssertion(secret, tok, "0"+sigNow, now) {
		t.Fatal("expected leading-zero timestamp to be rejected")
	}
	parts := strings.Split(sigNow, ".")
	if VerifyProxyAssertion(secret, tok, parts[0]+"."+strings.ToUpper(parts[1]), now) {
		t.Fatal("expected uppercase hex MAC to be rejected")
	}

	// Control char in JWKURL fails in http.NewRequestWithContext.
	badVerifier := NewIAPVerifier(IAPConfig{
		Required: true,
		JWKURL:   "https://example.com/\x7fbad",
	})
	if err := badVerifier.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error for control char in JWKURL")
	}

	// Duplicate X-Goog-IAP-JWT-Assertion fails closed with ErrIAPInvalidToken.
	reqDup := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/host", nil)
	reqDup.Header.Add(IAPAssertionHeader, "tok-1")
	reqDup.Header.Add(IAPAssertionHeader, "tok-2")
	if _, err := badVerifier.VerifyRequest(context.Background(), reqDup); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("dup IAP header err = %v, want ErrIAPInvalidToken", err)
	}

	// JWK filtering skips use=enc / alg=RS256 and rejects conflicting same-kid keys.
	k1, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k2, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k3, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	enc := func(k *ecdsa.PrivateKey, kid, use, alg string) map[string]string {
		return map[string]string{
			"kid": kid,
			"kty": "EC",
			"crv": "P-256",
			"use": use,
			"alg": alg,
			"x":   base64.RawURLEncoding.EncodeToString(k.PublicKey.X.Bytes()),
			"y":   base64.RawURLEncoding.EncodeToString(k.PublicKey.Y.Bytes()),
		}
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				enc(k1, "conflict", "sig", "ES256"),
				enc(k2, "conflict", "sig", "ES256"),
				enc(k3, "skip-enc", "enc", "ES256"),
				enc(k3, "skip-alg", "sig", "RS256"),
				enc(k3, "good", "sig", "ES256"),
			},
		})
	}))
	defer jwkSrv.Close()

	v := NewIAPVerifier(IAPConfig{Required: true, JWKURL: jwkSrv.URL})
	v.now = func() time.Time { return now }
	if err := v.fetchAndStoreKeys(context.Background()); err != nil {
		t.Fatalf("fetchAndStoreKeys: %v", err)
	}
	if len(v.keys) != 1 || v.keys["good"] == nil {
		t.Fatalf("expected only 'good' key stored, got %v", v.keys)
	}
}

func TestAuthHardenR287SignerTTLBoundaryAndStrictJSONEdges(t *testing.T) {
	signer, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner empty secret: %v", err)
	}
	if len(signer.KeyMaterial()) != 32 {
		t.Fatalf("KeyMaterial len = %d, want 32", len(signer.KeyMaterial()))
	}

	// Non-positive exp yields empty token.
	epoch := time.Unix(0, 0).UTC()
	signer.now = func() time.Time { return epoch }
	if tok := signer.SignHostWithTTL("ROOM12", -time.Second); tok == "" {
		// Negative TTL defaults to DefaultSessionTTL so exp > 0.
		t.Fatal("expected negative TTL to fall back to DefaultSessionTTL")
	}
	signer.now = func() time.Time { return time.Unix(-100000, 0).UTC() }
	if tok := signer.SignHostWithTTL("ROOM12", time.Second); tok != "" {
		t.Fatalf("expected empty token for non-positive exp, got %q", tok)
	}
	if tok := signer.SignPlayerWithTTL("ROOM12", "p1", time.Second); tok != "" {
		t.Fatalf("expected empty player token for non-positive exp, got %q", tok)
	}

	// Exact exp boundary: valid at exp-1, rejected at exp.
	base := time.Unix(1800000000, 0).UTC()
	signer.now = func() time.Time { return base }
	hTok := signer.SignHostWithTTL("room12", 10*time.Second)
	if role, _, ok := signer.VerifyAt(hTok, "ROOM12", base.Add(9*time.Second)); !ok || role != RoleHost {
		t.Fatalf("expected valid host token at exp-1, got role=%q ok=%v", role, ok)
	}
	if _, _, ok := signer.VerifyAt(hTok, "ROOM12", base.Add(10*time.Second)); ok {
		t.Fatal("expected expired host token at exact exp")
	}

	// Leading-zero exp rejected even with valid MAC.
	expStr := "0" + strconv.FormatInt(base.Add(10*time.Second).Unix(), 10)
	badPayload := "h|ROOM12|" + expStr
	badTok := badPayload + "|" + signer.macHex(badPayload)
	if _, _, ok := signer.VerifyAt(badTok, "ROOM12", base); ok {
		t.Fatal("expected leading-zero exp token to be rejected")
	}

	// decodeStrictJSONObject rejections.
	var dst map[string]any
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"invalid_utf8", []byte{0xff, 0xfe}},
		{"array", []byte(`[1,2]`)},
		{"dup_key", []byte(`{"email":"a","email":"b"}`)},
		{"non_canonical_case", []byte(`{"Email":"a"}`)},
		{"trailing_data", []byte(`{"email":"a"}{}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := decodeStrictJSONObject(tc.raw, []string{"email"}, &dst); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// IsTrustedProxyAddr CGNAT bounds and IPv6-mapped IPv4.
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"100.64.0.1:443", true},
		{"100.127.255.254:443", true},
		{"100.63.255.254:443", false},
		{"100.128.0.0:443", false},
		{"[::ffff:100.64.0.1]:443", true},
		{"[::ffff:198.51.100.1]:443", false},
		{"[::1]", false}, // bracketed IPv6 without port fails SplitHostPort/ParseIP
	} {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}

	// Sanity check hex import stays valid.
	if _, err := hex.DecodeString("deadbeef"); err != nil {
		t.Fatalf("hex sanity: %v", err)
	}
}

func TestAuthHardenR287ConcurrentOAuthIAPAndSignerRace(t *testing.T) {
	now := time.Unix(1800000000, 0).UTC()
	mgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r287",
		ClientSecret: "secret-r287",
		AuthURL:      "https://auth.example.com/authorize",
		CookieKey:    []byte("r287-concurrent-cookie-key-01234"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	mgr.now = func() time.Time { return now }

	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	proxySecret := []byte("r287-concurrent-proxy-secret-0123")
	iap := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/r287",
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		ProxySharedSecret: proxySecret,
	})
	iap.now = func() time.Time { return now }
	iap.keys["k1"] = &priv.PublicKey
	iap.fetchedAt = now
	validJWT := r287MakeIAPJWT(t, priv, "k1", "/projects/1/apps/r287", "admin@example.com", "sub-1", now)

	signer, err := NewSigner("r287-concurrent-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }

	sealedState, err := mgr.sealJSONWithAAD(oauthStatePayload{
		State:        "st-race",
		CodeVerifier: "ver-race",
		ReturnTo:     "/",
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				cb := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state=st-race&error=a&error=b", nil)
				cb.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
				rec := httptest.NewRecorder()
				mgr.HandleCallback(nil).ServeHTTP(rec, cb)
				_, _ = mgr.ReadSession(cb)

				pa := SignProxyAssertion(proxySecret, validJWT, now)
				_ = VerifyProxyAssertion(proxySecret, validJWT, pa, now)
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/host", nil)
				req.Header.Set(ProxyIAPAssertionHeader, validJWT)
				req.Header.Set(ProxyAuthHeader, pa)
				_, _ = iap.VerifyRequest(context.Background(), req)

				pid := fmt.Sprintf("p%d-%d", i, j)
				tok := signer.SignPlayer("ROOM12", pid)
				_, _, _ = signer.VerifyAt(tok, "ROOM12", now)
			}
		}()
	}
	wg.Wait()
}
