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
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func r267KeyAndJWK(t *testing.T, kid string) (*ecdsa.PrivateKey, map[string]any) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	xBuf := make([]byte, 32)
	yBuf := make([]byte, 32)
	priv.PublicKey.X.FillBytes(xBuf)
	priv.PublicKey.Y.FillBytes(yBuf)
	jwk := map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(xBuf),
		"y":   base64.RawURLEncoding.EncodeToString(yBuf),
	}
	return priv, jwk
}

func r267SignES256(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	payBytes, _ := json.Marshal(claims)
	signed := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(payBytes)
	digest := sha256.Sum256([]byte(signed))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign failed: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r267JWKSBytes(t *testing.T, keys ...map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}
	return b
}

func TestAuthHardenR267IAPClaimSkewEmailHygieneAndKeyRotation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	priv1, jwk1 := r267KeyAndJWK(t, "kid-r267-1")
	priv2, jwk2 := r267KeyAndJWK(t, "kid-r267-2")

	var useRotated atomic.Bool
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if useRotated.Load() {
			_, _ = w.Write(r267JWKSBytes(t, jwk2))
			return
		}
		badUse := map[string]any{"kid": "kid-enc", "kty": "EC", "crv": "P-256", "use": "enc", "alg": "ES256", "x": jwk1["x"], "y": jwk1["y"]}
		badAlg := map[string]any{"kid": "kid-rs", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "RS256", "x": jwk1["x"], "y": jwk1["y"]}
		offCurve := map[string]any{
			"kid": "kid-off",
			"kty": "EC",
			"crv": "P-256",
			"x":   base64.RawURLEncoding.EncodeToString(big.NewInt(1).FillBytes(make([]byte, 32))),
			"y":   base64.RawURLEncoding.EncodeToString(big.NewInt(1).FillBytes(make([]byte, 32))),
		}
		_, _ = w.Write(r267JWKSBytes(t, badUse, badAlg, offCurve, jwk1))
	}))
	defer jwkSrv.Close()

	proxySecret := []byte("r267-proxy-hmac-secret-material")
	curNow := now
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/100/apps/quiz-r267",
		AdminEmails:       ParseAdminEmails("ADMIN@example.test"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return curNow }

	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/100/apps/quiz-r267",
			"sub":   "accounts.google.com:subject-r267",
			"email": "admin@example.test",
			"iat":   now.Unix(),
			"exp":   now.Unix() + 300,
		}
	}

	// Claim skew boundary checks.
	cases := []struct {
		name    string
		mutate  func(map[string]any)
		wantErr error
	}{
		{"nbfAtPlus30", func(c map[string]any) { c["nbf"] = now.Unix() + 30 }, nil},
		{"nbfAtPlus31", func(c map[string]any) { c["nbf"] = now.Unix() + 31 }, ErrIAPInvalidToken},
		{"nbfEqualsExp", func(c map[string]any) { c["exp"] = now.Unix() + 10; c["nbf"] = now.Unix() + 10 }, ErrIAPInvalidToken},
		{"nbfNegative", func(c map[string]any) { c["nbf"] = -1 }, ErrIAPInvalidToken},
		{"expAtMinus29", func(c map[string]any) { c["iat"] = now.Unix() - 100; c["exp"] = now.Unix() - 29 }, nil},
		{"expAtMinus30", func(c map[string]any) { c["iat"] = now.Unix() - 100; c["exp"] = now.Unix() - 30 }, ErrIAPInvalidToken},
		{"iatAtPlus30", func(c map[string]any) { c["iat"] = now.Unix() + 30; c["exp"] = now.Unix() + 60 }, nil},
		{"iatAtPlus31", func(c map[string]any) { c["iat"] = now.Unix() + 31; c["exp"] = now.Unix() + 60 }, ErrIAPInvalidToken},
		{"expEqualsIat", func(c map[string]any) { c["exp"] = c["iat"] }, ErrIAPInvalidToken},
		{"asciiOuterSpacesEmail", func(c map[string]any) { c["email"] = "  ADMIN@EXAMPLE.TEST  " }, nil},
		{"nbspEmailRejected", func(c map[string]any) { c["email"] = "\u00a0admin@example.test" }, ErrIAPInvalidToken},
		{"zwspEmailRejected", func(c map[string]any) { c["email"] = "admin\u200b@example.test" }, ErrIAPInvalidToken},
		{"tabEmailRejected", func(c map[string]any) { c["email"] = "ad\tmin@example.test" }, ErrIAPInvalidToken},
		{"bidiSubRejected", func(c map[string]any) { c["sub"] = "sub\u202e-r267" }, ErrIAPInvalidToken},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := baseClaims()
			tc.mutate(claims)
			tok := r267SignES256(t, priv1, "kid-r267-1", claims)
			_, err := v.VerifyToken(context.Background(), tok, now)
			if tc.wantErr == nil && err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v, want %v", err, tc.wantErr)
			}
		})
	}

	// Filtered JWKs must not be usable.
	for _, skippedKid := range []string{"kid-enc", "kid-rs", "kid-off"} {
		tok := r267SignES256(t, priv1, skippedKid, baseClaims())
		if _, err := v.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("kid %s err=%v, want ErrIAPUnknownKey", skippedKid, err)
		}
	}

	// Duplicate proxy headers fail closed with ErrIAPInvalidProxyAuth; partial proxy headers return ErrIAPMissingHeader.
	validTok := r267SignES256(t, priv1, "kid-r267-1", baseClaims())
	sig := SignProxyAssertion(proxySecret, validTok, now)

	dupJWTReq := httptest.NewRequest(http.MethodGet, "/host", nil)
	dupJWTReq.Header.Add(ProxyIAPAssertionHeader, validTok)
	dupJWTReq.Header.Add(ProxyIAPAssertionHeader, validTok)
	dupJWTReq.Header.Set(ProxyAuthHeader, sig)
	if _, err := v.VerifyRequest(context.Background(), dupJWTReq); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("dup ProxyIAPAssertionHeader err=%v, want ErrIAPInvalidProxyAuth", err)
	}

	dupAuthReq := httptest.NewRequest(http.MethodGet, "/host", nil)
	dupAuthReq.Header.Set(ProxyIAPAssertionHeader, validTok)
	dupAuthReq.Header.Add(ProxyAuthHeader, sig)
	dupAuthReq.Header.Add(ProxyAuthHeader, sig)
	if _, err := v.VerifyRequest(context.Background(), dupAuthReq); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("dup ProxyAuthHeader err=%v, want ErrIAPInvalidProxyAuth", err)
	}

	onlyJWTReq := httptest.NewRequest(http.MethodGet, "/host", nil)
	onlyJWTReq.Header.Set(ProxyIAPAssertionHeader, validTok)
	if _, err := v.VerifyRequest(context.Background(), onlyJWTReq); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("only ProxyIAPAssertionHeader err=%v, want ErrIAPMissingHeader", err)
	}

	// Key rotation after cache TTL drops kid-r267-1 and trusts kid-r267-2.
	useRotated.Store(true)
	curNow = now.Add(jwkCacheTTL + time.Second)
	rotClaims := baseClaims()
	rotClaims["iat"] = curNow.Unix()
	rotClaims["exp"] = curNow.Unix() + 300
	tok2 := r267SignES256(t, priv2, "kid-r267-2", rotClaims)
	if _, err := v.VerifyToken(context.Background(), tok2, curNow); err != nil {
		t.Fatalf("rotated key verify failed: %v", err)
	}
	tok1After := r267SignES256(t, priv1, "kid-r267-1", rotClaims)
	if _, err := v.VerifyToken(context.Background(), tok1After, curNow); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("old key after rotation err=%v, want ErrIAPUnknownKey", err)
	}
}

func TestAuthHardenR267OAuthCallbackTTLRevokeAndDisconnectEdges(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var revoked atomic.Int32
	var tokenRespMode atomic.Value
	tokenRespMode.Store("ok")
	var expiresInVal atomic.Int64
	expiresInVal.Store(60)
	var userVerified atomic.Bool
	userVerified.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/token":
			switch tokenRespMode.Load().(string) {
			case "bad_type":
				_, _ = w.Write([]byte(`{"access_token":"r267-tok-mac","expires_in":3600,"token_type":"MAC"}`))
			case "padded_id":
				hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
				pay := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"nonce-r267"}`)) + "="
				_, _ = w.Write([]byte(`{"access_token":"r267-tok-pad","expires_in":3600,"token_type":"Bearer","id_token":"` + hdr + `.` + pay + `.sig"}`))
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "r267-tok-ok",
					"expires_in":   expiresInVal.Load(),
					"token_type":   "Bearer",
				})
			}
		case "/userinfo":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.test",
				"email_verified": userVerified.Load(),
			})
		case "/revoke":
			revoked.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r267",
		ClientSecret: "secret-r267",
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo",
		RevokeURL:    srv.URL + "/revoke",
		CookieKey:    []byte("r267-oauth-cookie-master-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth failed: %v", err)
	}
	oauth.now = func() time.Time { return now }

	sealState := func(state string) string {
		s, err := oauth.sealJSONWithAAD(oauthStatePayload{
			State:        state,
			Nonce:        "nonce-r267",
			CodeVerifier: "verifier-r267",
			ReturnTo:     "/host",
			ExpiresAt:    now.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("sealJSONWithAAD failed: %v", err)
		}
		return s
	}

	callCB := func(rawQuery string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?"+rawQuery, nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealState("st-r267")})
		rec := httptest.NewRecorder()
		oauth.HandleCallback(nil)(rec, req)
		return rec
	}

	// Duplicate state and duplicate code query params rejected.
	if loc := callCB("state=st-r267&state=other&code=c1").Header().Get("Location"); !strings.Contains(loc, "oauth_error=state_mismatch") {
		t.Fatalf("dup state loc=%q", loc)
	}
	if loc := callCB("state=st-r267&code=c1&code=c2").Header().Get("Location"); !strings.Contains(loc, "oauth_error=invalid_code") {
		t.Fatalf("dup code loc=%q", loc)
	}

	// Unsupported token_type rejected.
	tokenRespMode.Store("bad_type")
	if loc := callCB("state=st-r267&code=c1").Header().Get("Location"); !strings.Contains(loc, "oauth_error=token_exchange_failed") {
		t.Fatalf("bad token_type loc=%q", loc)
	}

	// Padded base64 id_token rejected and access token revoked.
	revoked.Store(0)
	tokenRespMode.Store("padded_id")
	if loc := callCB("state=st-r267&code=c1").Header().Get("Location"); !strings.Contains(loc, "oauth_error=nonce_mismatch") {
		t.Fatalf("padded id_token loc=%q", loc)
	}
	if revoked.Load() != 1 {
		t.Fatalf("expected 1 revoke on padded id_token, got %d", revoked.Load())
	}

	// Unverified userinfo email rejected and access token revoked.
	revoked.Store(0)
	tokenRespMode.Store("ok")
	userVerified.Store(false)
	if loc := callCB("state=st-r267&code=c1").Header().Get("Location"); !strings.Contains(loc, "oauth_error=userinfo_failed") {
		t.Fatalf("unverified email loc=%q", loc)
	}
	if revoked.Load() != 1 {
		t.Fatalf("expected 1 revoke on unverified email, got %d", revoked.Load())
	}

	// expires_in clamping: 60 -> 3600, 61 -> 61, 200000 -> 86400.
	userVerified.Store(true)
	for _, tc := range []struct {
		in   int64
		want int
	}{
		{60, 3600},
		{61, 61},
		{200000, maxOAuthSessionTTL},
	} {
		expiresInVal.Store(tc.in)
		rec := callCB("state=st-r267&code=c1")
		var gotMaxAge int
		for _, c := range rec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				gotMaxAge = c.MaxAge
			}
		}
		if gotMaxAge != tc.want {
			t.Fatalf("expires_in=%d MaxAge=%d, want %d", tc.in, gotMaxAge, tc.want)
		}
	}

	// HandleDisconnect revokes expired session cookie (valid AAD) and skips wrong AAD cookie.
	expiredCookie, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "r267-expired-tok",
		ExpiresAt:   now.Add(-time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("seal expired session: %v", err)
	}
	revoked.Store(0)
	discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: expiredCookie})
	discRec := httptest.NewRecorder()
	oauth.HandleDisconnect()(discRec, discReq)
	if discRec.Code != http.StatusOK || revoked.Load() != 1 {
		t.Fatalf("expired disconnect code=%d revoked=%d, want 200/1", discRec.Code, revoked.Load())
	}

	wrongAADCookie, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "r267-wrong-aad-tok",
		ExpiresAt:   now.Add(time.Hour).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("seal wrong AAD session: %v", err)
	}
	revoked.Store(0)
	discReq2 := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discReq2.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: wrongAADCookie})
	discRec2 := httptest.NewRecorder()
	oauth.HandleDisconnect()(discRec2, discReq2)
	if discRec2.Code != http.StatusOK || revoked.Load() != 0 {
		t.Fatalf("wrong AAD disconnect code=%d revoked=%d, want 200/0", discRec2.Code, revoked.Load())
	}

	// HandleStart rejects AuthURL with userinfo and keeps Cache-Control/Referrer-Policy.
	badStart, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r267",
		ClientSecret: "secret-r267",
		AuthURL:      "https://user:pass@example.test/auth",
		CookieKey:    []byte("r267-oauth-cookie-master-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth badStart failed: %v", err)
	}
	startRec := httptest.NewRecorder()
	badStart.HandleStart(nil)(startRec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start", nil))
	if startRec.Code != http.StatusInternalServerError || startRec.Header().Get("Cache-Control") != "no-store" || startRec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("bad AuthURL start code=%d headers=%v", startRec.Code, startRec.Header())
	}
}

func TestAuthHardenR267SessionTokenBoundariesAndProxyCIDR(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	s1, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner ephemeral 1 failed: %v", err)
	}
	s2, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner ephemeral 2 failed: %v", err)
	}
	s1.now = func() time.Time { return now }
	s2.now = func() time.Time { return now }

	hostTok := s1.SignHostWithTTL("ROOM26", 0)
	if role, _, ok := s1.VerifyAt(hostTok, "room26", now.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
		t.Fatalf("expected valid host token at ttl-1s, got role=%s ok=%v", role, ok)
	}
	if _, _, ok := s1.VerifyAt(hostTok, "ROOM26", now.Add(DefaultSessionTTL)); ok {
		t.Fatalf("expected expired host token at exact exp")
	}
	if _, _, ok := s2.VerifyAt(hostTok, "ROOM26", now); ok {
		t.Fatalf("ephemeral signers must not cross-verify")
	}

	// Leading-zero exp with valid MAC and uppercase hex MAC rejected.
	leadPayload := "h|ROOM26|01800003600"
	leadTok := leadPayload + "|" + s1.macHex(leadPayload)
	if _, _, ok := s1.VerifyAt(leadTok, "ROOM26", now); ok {
		t.Fatalf("expected leading-zero exp rejected")
	}
	pTok := s1.SignPlayerWithTTL("ROOM26", "player-alpha", 0)
	parts := strings.Split(pTok, "|")
	parts[4] = strings.ToUpper(parts[4])
	if _, _, ok := s1.VerifyAt(strings.Join(parts, "|"), "ROOM26", now); ok {
		t.Fatalf("expected uppercase MAC rejected")
	}

	// Unicode foldings do not alias ASCII room codes.
	for _, nonASCII := range []string{"ROOM\u0131", "ROOM\u017f"} {
		tok := s1.SignHost(nonASCII)
		if _, _, ok := s1.VerifyAt(tok, "ROOMI", now); ok {
			t.Fatalf("non-ASCII room %q aliased ROOMI", nonASCII)
		}
		if _, _, ok := s1.VerifyAt(tok, "ROOMS", now); ok {
			t.Fatalf("non-ASCII room %q aliased ROOMS", nonASCII)
		}
	}

	// IsTrustedProxyAddr CGNAT bounds, RFC 5737 doc IP, and IPv6 zone ID.
	proxyCases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"[::1]:443", true},
		{"100.64.0.1:8080", true},
		{"100.127.255.254:8080", true},
		{"100.63.255.255:8080", false},
		{"100.128.0.0:8080", false},
		{"198.51.100.1:443", false},
		{"[fe80::1%eth0]:8080", false},
	}
	for _, tc := range proxyCases {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Fatalf("IsTrustedProxyAddr(%q)=%v, want %v", tc.addr, got, tc.want)
		}
	}

	// decodeStrictJSONObject rejects Unicode-escaped duplicates, non-canonical casing, and trailing objects.
	var dst map[string]any
	if err := decodeStrictJSONObject([]byte(`{"nonce":"a","n\u006fnce":"b"}`), []string{"nonce"}, &dst); err == nil {
		t.Fatalf("expected unicode-escaped duplicate key rejected")
	}
	if err := decodeStrictJSONObject([]byte(`{"N\u006fnce":"a"}`), []string{"nonce"}, &dst); err == nil {
		t.Fatalf("expected unicode-escaped non-canonical key rejected")
	}
	if err := decodeStrictJSONObject([]byte(`{"nonce":"a"}{}`), []string{"nonce"}, &dst); err == nil {
		t.Fatalf("expected trailing JSON object rejected")
	}
}

func TestAuthHardenR267ConcurrentIAPRotationOAuthAndSignerRace(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	priv, jwk := r267KeyAndJWK(t, "kid-r267-race")
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(r267JWKSBytes(t, jwk))
	}))
	defer jwkSrv.Close()

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/100/apps/race-r267",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      jwkSrv.URL,
	})
	v.now = func() time.Time { return now }
	tok := r267SignES256(t, priv, "kid-r267-race", map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/100/apps/race-r267",
		"sub":   "sub-r267",
		"email": "admin@example.test",
		"iat":   now.Unix(),
		"exp":   now.Unix() + 300,
	})

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r267",
		ClientSecret: "secret-r267",
		AuthURL:      "https://example.test/auth",
		CookieKey:    []byte("r267-race-oauth-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth failed: %v", err)
	}
	oauth.now = func() time.Time { return now }
	sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "r267-race-tok",
		ExpiresAt:   now.Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("seal session failed: %v", err)
	}

	signer, err := NewSigner("r267-race-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}
	signer.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 4 {
				case 0:
					req := httptest.NewRequest(http.MethodGet, "/host", nil)
					req.Header.Set(IAPAssertionHeader, tok)
					if _, err := v.VerifyRequest(context.Background(), req); err != nil {
						t.Errorf("concurrent VerifyRequest failed: %v", err)
						return
					}
				case 1:
					req := httptest.NewRequest(http.MethodGet, "/host", nil)
					req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
					if _, ok := oauth.ReadSession(req); !ok {
						t.Errorf("concurrent ReadSession failed")
						return
					}
				case 2:
					rec := httptest.NewRecorder()
					oauth.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/api/oauth/google/start?return_to=/host", nil))
					if rec.Code != http.StatusFound {
						t.Errorf("concurrent HandleStart status=%d", rec.Code)
						return
					}
				case 3:
					st := signer.SignHost("RACE26")
					if role, _, ok := signer.VerifyAt(st, "RACE26", now); !ok || role != RoleHost {
						t.Errorf("concurrent signer verify failed")
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
