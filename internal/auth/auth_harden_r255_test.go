package auth

import (
	"bytes"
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

func padR255Bytes32(b []byte) []byte {
	if len(b) >= 32 {
		return b[len(b)-32:]
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func signR255IAPJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hRaw, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cRaw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	return signR255RawIAPJWT(t, priv, hRaw, cRaw)
}

func signR255RawIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, hRaw, cRaw []byte) string {
	t.Helper()
	unsigned := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
	sum := sha256.Sum256([]byte(unsigned))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := append(padR255Bytes32(rInt.Bytes()), padR255Bytes32(sInt.Bytes())...)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR255SignerDomainSeparationASCIIFoldingAndClockEdges(t *testing.T) {
	master := []byte("r255-master-material-32bytes-ok!")
	labels := []string{subkeyLabelSessionHMAC, subkeyLabelProxyHMAC, subkeyLabelOAuthAESGCM, subkeyLabelKeyMaterial}
	seen := make(map[string]string)
	for _, lbl := range labels {
		k := DeriveSubkey(master, lbl)
		if len(k) != sha256.Size {
			t.Fatalf("DeriveSubkey(%q) len = %d, want 32", lbl, len(k))
		}
		if prev, dup := seen[string(k)]; dup {
			t.Fatalf("subkey collision between %q and %q", prev, lbl)
		}
		seen[string(k)] = lbl
		if !bytes.Equal(k, DeriveSubkey(master, lbl)) {
			t.Fatalf("DeriveSubkey(%q) not deterministic", lbl)
		}
	}

	signer, err := NewSigner("r255-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	baseNow := time.Unix(1800000000, 0).UTC()
	signer.now = func() time.Time { return baseNow }

	// Invalid token chars rejected.
	for _, bad := range []string{"", "AB|CD", "AB CD", "AB\x00CD", "AB\u200bCD", "AB\x7fCD", string([]byte{0xff, 0xfe})} {
		if tok := signer.SignHostWithTTL(bad, time.Minute); tok != "" {
			t.Errorf("SignHostWithTTL(%q) = %q, want empty", bad, tok)
		}
		if tok := signer.SignPlayerWithTTL("ROOM1", bad, time.Minute); tok != "" {
			t.Errorf("SignPlayerWithTTL(ROOM1,%q) = %q, want empty", bad, tok)
		}
	}

	// Non-positive ttl falls back to DefaultSessionTTL.
	hostTok := signer.SignHostWithTTL("room1", 0)
	if role, _, ok := signer.VerifyAt(hostTok, "ROOM1", baseNow.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
		t.Fatalf("ttl=0 fallback failed: (%q, %v)", role, ok)
	}
	if _, _, ok := signer.VerifyAt(hostTok, "ROOM1", baseNow.Add(DefaultSessionTTL)); ok {
		t.Fatal("host token must be expired at exact exp boundary")
	}

	// Pre-epoch clock yields empty token.
	signer.now = func() time.Time { return time.Unix(-100, 0) }
	if tok := signer.SignHostWithTTL("ROOM1", time.Second); tok != "" {
		t.Fatalf("pre-epoch SignHostWithTTL = %q, want empty", tok)
	}
	signer.now = func() time.Time { return baseNow }

	// Length ceiling on playerID exceeding maxSessionTokenLen.
	if tok := signer.SignPlayerWithTTL("ROOM1", strings.Repeat("p", maxSessionTokenLen), time.Minute); tok != "" {
		t.Fatalf("oversized playerID token = %q, want empty", tok)
	}

	// ASCII-only case folding prevents Unicode alias attacks.
	if got := asciiToUpper("r\u0131m\u017f\u00df"); got != "R\u0131M\u017f\u00df" {
		t.Fatalf("asciiToUpper folded non-ASCII: %q", got)
	}
	if got := asciiToLower("\u212aEY@Example.TEST"); got != "\u212aey@example.test" {
		t.Fatalf("asciiToLower folded Kelvin sign: %q", got)
	}
	if _, _, ok := signer.VerifyAt(hostTok, "R\u0131OM1", baseNow); ok {
		t.Fatal("Unicode dotless-i room must not verify ASCII token")
	}
	if _, _, ok := signer.VerifyAt(strings.ToUpper(hostTok), "ROOM1", baseNow); ok {
		t.Fatal("uppercase hex MAC must be rejected")
	}
	// Leading-zero exp rejected.
	parts := strings.Split(hostTok, "|")
	parts[2] = "0" + parts[2]
	if _, _, ok := signer.VerifyAt(strings.Join(parts, "|"), "ROOM1", baseNow); ok {
		t.Fatal("leading-zero exp must be rejected")
	}
	// Extra pipe segment rejected.
	if _, _, ok := signer.VerifyAt(hostTok+"|extra", "ROOM1", baseNow); ok {
		t.Fatal("extra segment must be rejected")
	}
	// Nil signer fails closed.
	var nilSigner *Signer
	if nilSigner.SignHost("ROOM1") != "" || nilSigner.SignPlayer("ROOM1", "p1") != "" || nilSigner.KeyMaterial() != nil {
		t.Fatal("nil signer must return empty/nil")
	}
	if _, _, ok := nilSigner.Verify(hostTok, "ROOM1"); ok {
		t.Fatal("nil signer Verify must return false")
	}

	// Admin email allowlist resists Kelvin sign Unicode folding.
	v := NewIAPVerifier(IAPConfig{AdminEmails: ParseAdminEmails("admin@example.test")})
	if v.IsAllowedEmail("admin@example.test") != true {
		t.Fatal("expected exact admin email allowed")
	}
	if v.IsAllowedEmail("\u212a@example.test") {
		t.Fatal("Kelvin sign must not match ASCII email")
	}
}

func TestAuthHardenR255IAPStrictJWTHeadersSingleflightCooldownAndProxyAuth(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	otherPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey other: %v", err)
	}

	var fetchCount atomic.Int64
	fetchStarted := make(chan struct{}, 4)
	releaseFetch := make(chan struct{})
	var blockOnce sync.Once

	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fetchCount.Add(1)
		if n == 1 {
			blockOnce.Do(func() {
				fetchStarted <- struct{}{}
				<-releaseFetch
			})
		}
		if r.URL.Query().Get("redir") == "1" {
			http.Redirect(w, r, "https://example.test/elsewhere", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{
				// Valid key (duplicated identically -> should still be accepted).
				{
					"kid": "k-valid", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.Y.Bytes())),
				},
				{
					"kid": "k-valid", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.Y.Bytes())),
				},
				// Ambiguous duplicate kid with conflicting key -> dropped.
				{
					"kid": "k-dup", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.Y.Bytes())),
				},
				{
					"kid": "k-dup", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(otherPriv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(otherPriv.PublicKey.Y.Bytes())),
				},
				// Off-curve point -> ignored.
				{
					"kid": "k-offcurve", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(big.NewInt(1).Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(big.NewInt(1).Bytes())),
				},
				// Wrong use/alg/crv -> ignored.
				{
					"kid": "k-enc", "kty": "EC", "crv": "P-256", "use": "enc", "alg": "ES256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.Y.Bytes())),
				},
				{
					"kid": "k-rs", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "RS256",
					"x": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.X.Bytes())),
					"y": base64.RawURLEncoding.EncodeToString(padR255Bytes32(priv.PublicKey.Y.Bytes())),
				},
			},
		})
	}))
	defer jwkSrv.Close()

	now := time.Unix(1800000100, 0).UTC()
	secret := []byte("r255-iap-proxy-secret")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/99/apps/r255",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }

	// Singleflight: leader starts fetch, canceled waiter returns context.Canceled without aborting leader.
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := v.getKey(context.Background(), "k-valid")
		leaderErrCh <- err
	}()
	<-fetchStarted
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := v.getKey(cancelCtx, "k-valid"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled singleflight waiter err = %v, want context.Canceled", err)
	}
	close(releaseFetch)
	if err := <-leaderErrCh; err != nil {
		t.Fatalf("leader getKey failed: %v", err)
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("expected 1 singleflight fetch, got %d", fetchCount.Load())
	}

	// Cooldown suppresses repeated unknown-kid fetch storms.
	for range 5 {
		if _, err := v.getKey(context.Background(), "k-missing"); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("missing kid err = %v, want ErrIAPUnknownKey", err)
		}
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("cooldown failed: fetchCount = %d, want 1", fetchCount.Load())
	}

	// Dropped keys return ErrIAPUnknownKey.
	for _, dropped := range []string{"k-dup", "k-offcurve", "k-enc", "k-rs"} {
		if _, err := v.getKey(context.Background(), dropped); !errors.Is(err, ErrIAPUnknownKey) {
			t.Errorf("dropped kid %q err = %v, want ErrIAPUnknownKey", dropped, err)
		}
	}

	// Redirect on JWKURL fails closed because CheckRedirect returns ErrUseLastResponse.
	redirVerifier := NewIAPVerifier(IAPConfig{JWKURL: jwkSrv.URL + "?redir=1"})
	if err := redirVerifier.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected redirect JWK fetch to fail")
	}

	// Strict JWT header & claims invariants.
	ctx := context.Background()
	validClaims := map[string]any{
		"iss": iapIssuer, "aud": "/projects/99/apps/r255", "sub": "s1",
		"email": "admin@example.test", "iat": now.Unix() - 10, "exp": now.Unix() + 60,
	}
	badJWTs := []struct {
		name string
		jwt  string
	}{
		{"crit_header", signR255IAPJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k-valid", "crit": []string{"exp"}}, validClaims)},
		{"dup_header_key", signR255RawIAPJWT(t, priv, []byte(`{"alg":"ES256","alg":"ES256","kid":"k-valid"}`), []byte(`{"iss":"https://cloud.google.com/iap","aud":"/projects/99/apps/r255","sub":"s1","email":"admin@example.test","iat":1800000090,"exp":1800000160}`))},
		{"non_canon_header_case", signR255RawIAPJWT(t, priv, []byte(`{"Alg":"ES256","kid":"k-valid"}`), []byte(`{"iss":"https://cloud.google.com/iap","aud":"/projects/99/apps/r255","sub":"s1","email":"admin@example.test","iat":1800000090,"exp":1800000160}`))},
		{"non_canon_claim_case", signR255RawIAPJWT(t, priv, []byte(`{"alg":"ES256","kid":"k-valid"}`), []byte(`{"iss":"https://cloud.google.com/iap","aud":"/projects/99/apps/r255","sub":"s1","Email":"admin@example.test","iat":1800000090,"exp":1800000160}`))},
		{"oversized_kid", signR255IAPJWT(t, priv, map[string]any{"alg": "ES256", "kid": strings.Repeat("k", maxIAPKidLen+1)}, validClaims)},
		{"space_kid", signR255IAPJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k valid"}, validClaims)},
		{"exp_exact_skew_boundary", signR255IAPJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k-valid"}, map[string]any{
			"iss": iapIssuer, "aud": "/projects/99/apps/r255", "sub": "s1", "email": "admin@example.test",
			"iat": now.Unix() - 100, "exp": now.Unix() - 30,
		})},
	}
	for _, tc := range badJWTs {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := v.VerifyToken(ctx, tc.jwt, now); !errors.Is(err, ErrIAPInvalidToken) {
				t.Fatalf("VerifyToken err = %v, want ErrIAPInvalidToken", err)
			}
		})
	}

	// Valid token at exp == unixNow - 29 passes skew.
	edgeOK := signR255IAPJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k-valid"}, map[string]any{
		"iss": iapIssuer, "aud": "/projects/99/apps/r255", "sub": "s1", "email": "admin@example.test",
		"iat": now.Unix() - 100, "exp": now.Unix() - 29,
	})
	if ident, err := v.VerifyToken(ctx, edgeOK, now); err != nil || !ident.IsAdmin {
		t.Fatalf("exp -29s skew boundary failed: ident=%+v err=%v", ident, err)
	}

	// VerifyRequest multi-value primary header rejected.
	reqMulti := httptest.NewRequest(http.MethodGet, "/", nil)
	reqMulti.Header.Add(IAPAssertionHeader, edgeOK)
	reqMulti.Header.Add(IAPAssertionHeader, edgeOK)
	if _, err := v.VerifyRequest(ctx, reqMulti); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("multi IAPAssertionHeader err = %v, want ErrIAPInvalidToken", err)
	}
	// VerifyRequest proxy header attestation uppercase hex rejected.
	goodSig := SignProxyAssertion(secret, edgeOK, now)
	ts, macHex, _ := strings.Cut(goodSig, ".")
	if VerifyProxyAssertion(secret, edgeOK, ts+"."+strings.ToUpper(macHex), now) {
		t.Fatal("uppercase hex proxy attestation must be rejected")
	}
	if VerifyProxyAssertion(secret, edgeOK, "0"+ts+"."+macHex, now) {
		t.Fatal("leading-zero ts proxy attestation must be rejected")
	}
}

func TestAuthHardenR255GoogleOAuthPKCEStateNonceAADAndRedirectBounds(t *testing.T) {
	var revokeCalls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-r255-valid",
				"expires_in":   120,
				"token_type":   "Bearer",
				"id_token":     "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`)) + ".s",
			})
		case "/token-bad-type":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "token_type": "MAC"})
		case "/userinfo-unverified":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"email": "user@example.test", "email_verified": false})
		case "/userinfo-dup":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"email":"user@example.test","email_verified":false,"email_verified":true}`))
		case "/revoke":
			revokeCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Unix(1800000200, 0).UTC()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r255",
		ClientSecret: "csec-r255",
		AuthURL:      srv.URL + "/auth",
		TokenURL:     srv.URL + "/token",
		UserInfoURL:  srv.URL + "/userinfo-unverified",
		RevokeURL:    srv.URL + "/revoke",
		CookieKey:    []byte("r255-oauth-cookie-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }

	// AAD cross-purpose isolation.
	sealedState, err := g.sealJSONWithAAD(oauthStatePayload{State: "s1", CodeVerifier: "v1"}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	var sess GoogleOAuthSession
	if err := g.openJSONWithAAD(sealedState, &sess, oauthAADSession); err == nil {
		t.Fatal("state ciphertext must not open with session AAD")
	}
	if err := g.openJSONWithAAD(strings.Repeat("a", maxOAuthCookieLen+1), &sess, oauthAADSession); err == nil {
		t.Fatal("oversized ciphertext must fail")
	}

	// verifyIDTokenNonce strict checks.
	goodPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"n1"}`))
	if err := verifyIDTokenNonce("h."+goodPayload+".s", "n1"); err != nil {
		t.Fatalf("valid nonce rejected: %v", err)
	}
	for _, badTok := range []string{
		"h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"n1","nonce":"n1"}`)) + ".s",
		"h." + base64.RawURLEncoding.EncodeToString([]byte(`{"Nonce":"n1"}`)) + ".s",
		"h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"n1"} {}`)) + ".s",
		"h." + goodPayload,
		strings.Repeat("x", maxOAuthIDTokenLen+1),
	} {
		if err := verifyIDTokenNonce(badTok, "n1"); err == nil {
			t.Errorf("verifyIDTokenNonce accepted %q", badTok)
		}
	}

	// exchangeCode rejects non-Bearer token_type.
	gBadTok := *g
	gBadTok.cfg.TokenURL = srv.URL + "/token-bad-type"
	if _, err := gBadTok.exchangeCode(context.Background(), "code1", "https://app.example.test/cb", "ver"); err == nil {
		t.Fatal("expected non-Bearer token_type error")
	}

	// fetchUserEmail rejects unverified and duplicate email_verified.
	if _, err := g.fetchUserEmail(context.Background(), "tok"); err == nil {
		t.Fatal("expected unverified email rejection")
	}
	gDupUI := *g
	gDupUI.cfg.UserInfoURL = srv.URL + "/userinfo-dup"
	if _, err := gDupUI.fetchUserEmail(context.Background(), "tok"); err == nil {
		t.Fatal("expected duplicate email_verified rejection")
	}

	// redirectURL precedence and sanitizeHostHeader canonical port checks.
	for _, badHost := range []string{"example.test:0443", "example.test:+80", "example.test:0", "user@example.test", "example.test/path", "example.test:", strings.Repeat("a", 254)} {
		if got := sanitizeHostHeader(badHost); got != "" {
			t.Errorf("sanitizeHostHeader(%q) = %q, want empty", badHost, got)
		}
	}
	reqTrusted := httptest.NewRequest(http.MethodGet, "http://internal:8080/", nil)
	reqTrusted.RemoteAddr = "100.64.0.1:1234"
	reqTrusted.Host = "internal:8080"
	reqTrusted.Header.Set("X-Forwarded-Host", "edge.example.test")
	reqTrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := g.redirectURL(reqTrusted); got != "https://edge.example.test/api/oauth/google/callback" {
		t.Fatalf("trusted redirectURL = %q", got)
	}
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://direct.example.test/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.5:1234"
	reqUntrusted.Host = "direct.example.test"
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	if got := g.redirectURL(reqUntrusted); got != "http://direct.example.test/api/oauth/google/callback" {
		t.Fatalf("untrusted redirectURL = %q", got)
	}
	gBase := *g
	gBase.cfg.PublicBaseURL = "https://base.example.test///"
	if got := gBase.redirectURL(reqTrusted); got != "https://base.example.test/api/oauth/google/callback" {
		t.Fatalf("PublicBaseURL redirectURL = %q", got)
	}
	gBase.cfg.RedirectURL = "https://explicit.example.test/cb"
	if got := gBase.redirectURL(reqTrusted); got != "https://explicit.example.test/cb" {
		t.Fatalf("explicit RedirectURL = %q", got)
	}

	// Callback: duplicate state/code, sanitized error param, nonce mismatch revokes access token.
	cb := g.HandleCallback(nil)
	stateCookieVal, _ := g.sealJSONWithAAD(oauthStatePayload{
		State: "st-r255", Nonce: "nonce-r255", CodeVerifier: "ver-r255", ReturnTo: "/host", ExpiresAt: now.Add(5 * time.Minute).Unix(),
	}, oauthAADState)
	callCB := func(rawQuery string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "https://edge.example.test/api/oauth/google/callback?"+rawQuery, nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: stateCookieVal})
		rec := httptest.NewRecorder()
		cb.ServeHTTP(rec, req)
		return rec
	}
	if loc := callCB("state=st-r255&state=st-r255&code=c1").Header().Get("Location"); loc != "/host?oauth_error=state_mismatch" {
		t.Fatalf("dup state loc = %q", loc)
	}
	if loc := callCB("state=st-r255&code=c1&code=c2").Header().Get("Location"); loc != "/host?oauth_error=invalid_code" {
		t.Fatalf("dup code loc = %q", loc)
	}
	if loc := callCB("state=st-r255&error=evil<script>").Header().Get("Location"); loc != "/host?oauth_error=oauth_error" {
		t.Fatalf("sanitized error loc = %q", loc)
	}
	if loc := callCB("state=st-r255&code=c1").Header().Get("Location"); loc != "/host?oauth_error=nonce_mismatch" {
		t.Fatalf("nonce mismatch loc = %q", loc)
	}
	if revokeCalls.Load() != 1 {
		t.Fatalf("expected nonce mismatch to revoke access token once, got %d", revokeCalls.Load())
	}

	// Disconnect revokes valid cookie session and ignores invalid token.
	sessCookie, _ := g.sealJSONWithAAD(GoogleOAuthSession{Email: "u@example.test", AccessToken: "tok-disc", ExpiresAt: now.Add(time.Hour).Unix()}, oauthAADSession)
	reqDisc := httptest.NewRequest(http.MethodPost, "https://edge.example.test/api/oauth/google/disconnect", nil)
	reqDisc.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sessCookie})
	recDisc := httptest.NewRecorder()
	g.HandleDisconnect().ServeHTTP(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK || revokeCalls.Load() != 2 {
		t.Fatalf("disconnect code=%d revokeCalls=%d", recDisc.Code, revokeCalls.Load())
	}
}

func TestAuthHardenR255ConcurrentIAPAndOAuthRace(t *testing.T) {
	signer, err := NewSigner("r255-concurrent-auth")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	oauthMgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	secret := signer.KeyMaterial()
	now := time.Now().UTC()

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 30 {
				room := "RM255"
				hTok := signer.SignHost(room)
				pTok := signer.SignPlayer(room, "player")
				if _, _, ok := signer.VerifyAt(hTok, room, now); !ok {
					t.Errorf("host verify failed %d-%d", id, i)
				}
				if _, _, ok := signer.VerifyAt(pTok, room, now); !ok {
					t.Errorf("player verify failed %d-%d", id, i)
				}
				att := SignProxyAssertion(secret, hTok, now)
				if !VerifyProxyAssertion(secret, hTok, att, now) {
					t.Errorf("proxy attestation failed %d-%d", id, i)
				}
				sealed, err := oauthMgr.sealJSONWithAAD(GoogleOAuthSession{
					Email:       "user@example.test",
					AccessToken: "tok-concurrent",
					ExpiresAt:   now.Add(time.Hour).Unix(),
				}, oauthAADSession)
				if err != nil {
					t.Errorf("seal failed: %v", err)
					continue
				}
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if _, ok := oauthMgr.ReadSession(req); !ok {
					t.Errorf("ReadSession failed %d-%d", id, i)
				}
			}
		}(g)
	}
	wg.Wait()
}
