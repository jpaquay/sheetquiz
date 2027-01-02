package auth

import (
	"bytes"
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
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r284RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r284RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r284SignES256(t *testing.T, key *ecdsa.PrivateKey, header, claims any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	p0 := base64.RawURLEncoding.EncodeToString(hb)
	p1 := base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(p0 + "." + p1))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("sign ES256: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return p0 + "." + p1 + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r284ECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	return k
}

func TestAuthHardenR284OAuthRedirectURLAndConfigGuards(t *testing.T) {
	var nilOAuth *GoogleOAuth
	if nilOAuth.Configured() {
		t.Fatal("nil GoogleOAuth must not report Configured")
	}

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "  cid-r284  ",
		ClientSecret: "  csec-r284  ",
		AuthURL:      "   ",
		TokenURL:     "   ",
		UserInfoURL:  "   ",
		RevokeURL:    "   ",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth ephemeral key: %v", err)
	}
	if !g.Configured() {
		t.Fatal("expected trimmed credentials to be configured")
	}
	if g.cfg.AuthURL != DefaultGoogleAuthURL || g.cfg.TokenURL != DefaultGoogleTokenURL ||
		g.cfg.UserInfoURL != DefaultGoogleUserURL || g.cfg.RevokeURL != DefaultGoogleRevokeURL {
		t.Fatalf("expected default Google URLs, got %+v", g.cfg)
	}
	sealed, err := g.sealJSONWithAAD(map[string]string{"k": "v"}, "aad-1")
	if err != nil || sealed == "" {
		t.Fatalf("ephemeral sealJSONWithAAD failed: %v", err)
	}

	// redirectURL precedence.
	req := httptest.NewRequest(http.MethodGet, "http://app.example.com/start", nil)
	req.Host = "app.example.com"
	req.RemoteAddr = "203.0.113.10:1234" // untrusted RFC 5737 TEST-NET
	req.Header.Set("X-Forwarded-Host", "evil.example.net")
	if got := g.redirectURL(req); got != "http://app.example.com/api/oauth/google/callback" {
		t.Fatalf("untrusted X-Forwarded-Host must be ignored, got %q", got)
	}

	reqTrusted := httptest.NewRequest(http.MethodGet, "http://app.example.com/start", nil)
	reqTrusted.Host = "app.example.com"
	reqTrusted.RemoteAddr = "100.64.0.5:8080" // trusted CGNAT proxy hop
	reqTrusted.Header.Set("X-Forwarded-Host", "proxy.example.org, evil.example.net")
	reqTrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := g.redirectURL(reqTrusted); got != "https://proxy.example.org/api/oauth/google/callback" {
		t.Fatalf("trusted proxy redirectURL = %q", got)
	}

	g.cfg.PublicBaseURL = "https://pub.example.org///"
	if got := g.redirectURL(reqTrusted); got != "https://pub.example.org/api/oauth/google/callback" {
		t.Fatalf("PublicBaseURL redirectURL = %q", got)
	}
	g.cfg.RedirectURL = "https://explicit.example.org/cb"
	if got := g.redirectURL(reqTrusted); got != "https://explicit.example.org/cb" {
		t.Fatalf("explicit RedirectURL = %q", got)
	}

	// sanitizeHostHeader edge cases.
	for _, bad := range []string{
		"",
		"host.example.com:",
		"host.example.com:0",
		"host.example.com:65536",
		"host.example.com:0443",
		"user@host.example.com",
		"host.example.com/path",
		"host.example.com?q=1",
		"host.example.com#frag",
		"host\u200b.example.com",
		strings.Repeat("a", 254),
	} {
		if got := sanitizeHostHeader(bad); got != "" {
			t.Errorf("sanitizeHostHeader(%q) = %q, want empty", bad, got)
		}
	}
}

func TestAuthHardenR284OAuthCallbackStateExpiryNonceAndErrorSanitize(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var revoked atomic.Int32
	var tokenType string
	var emailVerified bool
	var idToken string

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r284",
		ClientSecret: "csec-r284",
		AuthURL:      "https://auth.example.invalid/authorize",
		TokenURL:     "https://token.example.invalid/token",
		UserInfoURL:  "https://userinfo.example.invalid/me",
		RevokeURL:    "https://revoke.example.invalid/revoke",
		CookieKey:    bytes.Repeat([]byte{0x42}, 32),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	g.httpClient = &http.Client{
		Transport: r284RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Host {
			case "token.example.invalid":
				body, _ := json.Marshal(map[string]any{
					"access_token": "tok-r284-access",
					"expires_in":   120,
					"token_type":   tokenType,
					"id_token":     idToken,
				})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
			case "userinfo.example.invalid":
				body, _ := json.Marshal(map[string]any{
					"email":          "user-one@example.com",
					"email_verified": emailVerified,
				})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
			case "revoke.example.invalid":
				revoked.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			default:
				return nil, errors.New("unexpected host")
			}
		}),
	}

	makeStateCookie := func(st oauthStatePayload) *http.Cookie {
		t.Helper()
		val, err := g.sealJSONWithAAD(st, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		return &http.Cookie{Name: oauthStateCookieName, Value: val}
	}

	// Exact ExpiresAt == now is expired.
	cb := g.HandleCallback(nil)
	reqExp := httptest.NewRequest(http.MethodGet, "/cb?state=s1&code=c1", nil)
	reqExp.AddCookie(makeStateCookie(oauthStatePayload{
		State: "s1", Nonce: "n1", CodeVerifier: "v1", ReturnTo: "/host", ExpiresAt: now.Unix(),
	}))
	wExp := httptest.NewRecorder()
	cb(wExp, reqExp)
	if !strings.Contains(wExp.Header().Get("Location"), "oauth_error=state_expired") {
		t.Fatalf("expected state_expired redirect, got %q", wExp.Header().Get("Location"))
	}

	// Duplicate state/code query params and overlong code.
	for _, tc := range []struct {
		target string
		want   string
	}{
		{"/cb?state=s1&state=s1&code=c1", "oauth_error=state_mismatch"},
		{"/cb?state=s1&code=c1&code=c2", "oauth_error=invalid_code"},
		{"/cb?state=s1&code=" + strings.Repeat("a", maxOAuthCodeLen+1), "oauth_error=invalid_code"},
		{"/cb?state=s1&error=bad%20err%21", "oauth_error=oauth_error"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.target, nil)
		req.AddCookie(makeStateCookie(oauthStatePayload{
			State: "s1", Nonce: "n1", CodeVerifier: "v1", ReturnTo: "/host", ExpiresAt: now.Add(time.Minute).Unix(),
		}))
		w := httptest.NewRecorder()
		cb(w, req)
		if !strings.Contains(w.Header().Get("Location"), tc.want) {
			t.Errorf("%s: got Location=%q, want %q", tc.target, w.Header().Get("Location"), tc.want)
		}
	}

	// id_token nonce mismatch triggers best-effort token revoke.
	tokenType = "Bearer"
	emailVerified = true
	badClaims := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`))
	idToken = "e30." + badClaims + ".sig"
	reqNonce := httptest.NewRequest(http.MethodGet, "/cb?state=s1&code=c1", nil)
	reqNonce.AddCookie(makeStateCookie(oauthStatePayload{
		State: "s1", Nonce: "expected-nonce", CodeVerifier: "v1", ReturnTo: "/host", ExpiresAt: now.Add(time.Minute).Unix(),
	}))
	wNonce := httptest.NewRecorder()
	cb(wNonce, reqNonce)
	if !strings.Contains(wNonce.Header().Get("Location"), "oauth_error=nonce_mismatch") || revoked.Load() != 1 {
		t.Fatalf("nonce mismatch: loc=%q revoked=%d", wNonce.Header().Get("Location"), revoked.Load())
	}

	// Unsupported token_type rejected.
	tokenType = "MAC"
	idToken = ""
	reqTT := httptest.NewRequest(http.MethodGet, "/cb?state=s1&code=c1", nil)
	reqTT.AddCookie(makeStateCookie(oauthStatePayload{
		State: "s1", Nonce: "n1", CodeVerifier: "v1", ReturnTo: "/host", ExpiresAt: now.Add(time.Minute).Unix(),
	}))
	wTT := httptest.NewRecorder()
	cb(wTT, reqTT)
	if !strings.Contains(wTT.Header().Get("Location"), "oauth_error=token_exchange_failed") {
		t.Fatalf("unsupported token_type: loc=%q", wTT.Header().Get("Location"))
	}

	// Unverified email triggers revoke and userinfo_failed.
	tokenType = "Bearer"
	emailVerified = false
	reqUV := httptest.NewRequest(http.MethodGet, "/cb?state=s1&code=c1", nil)
	reqUV.AddCookie(makeStateCookie(oauthStatePayload{
		State: "s1", Nonce: "n1", CodeVerifier: "v1", ReturnTo: "/host", ExpiresAt: now.Add(time.Minute).Unix(),
	}))
	wUV := httptest.NewRecorder()
	cb(wUV, reqUV)
	if revoked.Load() != 2 || !strings.Contains(wUV.Header().Get("Location"), "oauth_error=") {
		t.Fatalf("unverified email: loc=%q revoked=%d", wUV.Header().Get("Location"), revoked.Load())
	}

	// sanitizeOAuthError length boundaries.
	exact64 := strings.Repeat("a", 64)
	if got := sanitizeOAuthError(exact64); got != exact64 {
		t.Errorf("64-char error altered: got %q", got)
	}
	if got := sanitizeOAuthError(strings.Repeat("a", 65)); got != "oauth_error" {
		t.Errorf("65-char error not sanitized: got %q", got)
	}

	// HandleStart with bad AuthURL returns 500.
	for _, badAuth := range []string{"ftp://auth.example.invalid", "https://user@auth.example.invalid", "https://auth.example.invalid#frag"} {
		g.cfg.AuthURL = badAuth
		w := httptest.NewRecorder()
		g.HandleStart(nil)(w, httptest.NewRequest(http.MethodGet, "/start", nil))
		if w.Code != http.StatusInternalServerError {
			t.Errorf("bad AuthURL %q: status=%d, want 500", badAuth, w.Code)
		}
	}
}

func TestAuthHardenR284IAPStrictClaimsProxyAndJWKGuards(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	priv := r284ECKey(t)
	pub := &priv.PublicKey

	const testAud = "/projects/123/global/backendServices/456"
	v := NewIAPVerifier(IAPConfig{
		Audience:          testAud,
		AdminEmails:       map[string]struct{}{"admin@example.com": {}},
		ProxySharedSecret: []byte("proxy-secret-r284"),
		JWKURL:            "https://jwks.example.invalid/keys",
	})
	v.now = func() time.Time { return now }
	v.keys["k1"] = pub
	v.fetchedAt = now

	baseHeader := map[string]any{"alg": "ES256", "kid": "k1"}
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   iapIssuer,
			"aud":   testAud,
			"sub":   "sub-r284",
			"email": "admin@example.com",
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 60,
		}
	}

	// Exact 30s skew boundaries on exp (exp <= now-30 fails) and nbf/iat (ts > now+30 fails).
	cExpOK := baseClaims()
	cExpOK["iat"] = now.Unix() - 60
	cExpOK["exp"] = now.Unix() - 29
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cExpOK), now); err != nil {
		t.Fatalf("exp=now-29 should pass skew: %v", err)
	}
	cExpBad := baseClaims()
	cExpBad["iat"] = now.Unix() - 60
	cExpBad["exp"] = now.Unix() - 30
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cExpBad), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("exp=now-30: got %v, want ErrIAPInvalidToken", err)
	}

	cNbfOK := baseClaims()
	cNbfOK["nbf"] = now.Unix() + 30
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cNbfOK), now); err != nil {
		t.Fatalf("nbf=now+30 should pass skew: %v", err)
	}
	cNbfBad := baseClaims()
	cNbfBad["nbf"] = now.Unix() + 31
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cNbfBad), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nbf=now+31: got %v, want ErrIAPInvalidToken", err)
	}
	cNbfGEExp := baseClaims()
	cNbfGEExp["nbf"] = cNbfGEExp["exp"]
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cNbfGEExp), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("nbf>=exp: got %v, want ErrIAPInvalidToken", err)
	}
	cCrit := map[string]any{"alg": "ES256", "kid": "k1", "crit": []string{"exp"}}
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, cCrit, baseClaims()), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("crit header: got %v, want ErrIAPInvalidToken", err)
	}
	cSpaceEmail := baseClaims()
	cSpaceEmail["email"] = "ad min@example.com"
	if _, err := v.VerifyToken(context.Background(), r284SignES256(t, priv, baseHeader, cSpaceEmail), now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("space in email: got %v, want ErrIAPInvalidToken", err)
	}

	// verifyProxyAssertionWithKey boundaries: uppercase hex, unixNow<=0, exact skew.
	proxyJWT := "a.b.c"
	signProxy := func(ts int64) string {
		tsStr := strconv.FormatInt(ts, 10)
		mac := hmac.New(sha256.New, v.proxyKey)
		_, _ = mac.Write([]byte(proxyAssertionMessage(tsStr, proxyJWT)))
		return tsStr + "." + hex.EncodeToString(mac.Sum(nil))
	}
	okAuth := signProxy(now.Unix() + proxyAuthMaxSkewSec)
	if !verifyProxyAssertionWithKey(v.proxyKey, proxyJWT, okAuth, now) {
		t.Fatal("expected exact +maxSkew proxy assertion to pass")
	}
	if verifyProxyAssertionWithKey(v.proxyKey, proxyJWT, strings.ToUpper(okAuth), now) {
		t.Fatal("expected uppercase hex MAC to fail")
	}
	if verifyProxyAssertionWithKey(v.proxyKey, proxyJWT, signProxy(now.Unix()+proxyAuthMaxSkewSec+1), now) {
		t.Fatal("expected +maxSkew+1 proxy assertion to fail")
	}
	if verifyProxyAssertionWithKey(v.proxyKey, proxyJWT, okAuth, time.Unix(0, 0)) {
		t.Fatal("expected unixNow<=0 to fail")
	}

	// fetchAndStoreKeys: duplicate identical kid retained, duplicate conflicting kid dropped as ambiguous,
	// off-curve ignored, oversize JWK body rejected.
	other := r284ECKey(t)
	x1 := base64.RawURLEncoding.EncodeToString(pub.X.Bytes())
	y1 := base64.RawURLEncoding.EncodeToString(pub.Y.Bytes())
	x2 := base64.RawURLEncoding.EncodeToString(other.PublicKey.X.Bytes())
	y2 := base64.RawURLEncoding.EncodeToString(other.PublicKey.Y.Bytes())
	offY := base64.RawURLEncoding.EncodeToString(new(big.Int).Add(pub.Y, big.NewInt(1)).Bytes())

	jwksPayload, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{
			{"kid": "same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x1, "y": y1},
			{"kid": "same", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x1, "y": y1},
			{"kid": "dup", "kty": "EC", "crv": "P-256", "x": x1, "y": y1},
			{"kid": "dup", "kty": "EC", "crv": "P-256", "x": x2, "y": y2},
			{"kid": "off", "kty": "EC", "crv": "P-256", "x": x1, "y": offY},
			{"kid": "bad crv", "kty": "EC", "crv": "P-256", "x": x1, "y": y1},
		},
	})
	v.httpClient = &http.Client{
		Transport: r284RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(jwksPayload)), Header: make(http.Header)}, nil
		}),
	}
	if err := v.fetchAndStoreKeys(context.Background()); err != nil {
		t.Fatalf("fetchAndStoreKeys: %v", err)
	}
	if _, ok := v.keys["same"]; !ok {
		t.Fatal("expected identical duplicate kid 'same' to remain valid")
	}
	for _, rejected := range []string{"dup", "off", "bad crv"} {
		if _, ok := v.keys[rejected]; ok {
			t.Errorf("expected kid %q to be excluded", rejected)
		}
	}

	// Oversized JWK body (>1 MiB) rejected.
	v.httpClient = &http.Client{
		Transport: r284RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("{"), (1<<20)+10))), Header: make(http.Header)}, nil
		}),
	}
	if err := v.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected oversized JWK response error")
	}
}

func TestAuthHardenR284SessionSignerAndStrictJSONEdges(t *testing.T) {
	var nilSigner *Signer
	if nilSigner.SignHost("ABC123") != "" || nilSigner.SignHostWithTTL("ABC123", time.Minute) != "" ||
		nilSigner.SignPlayer("ABC123", "p1") != "" || nilSigner.SignPlayerWithTTL("ABC123", "p1", time.Minute) != "" ||
		nilSigner.verifyMAC("payload", strings.Repeat("a", 64)) {
		t.Fatal("nil Signer methods must fail closed")
	}
	if _, _, ok := nilSigner.Verify("tok", "ABC123"); ok {
		t.Fatal("nil Signer Verify must fail closed")
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	s, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner ephemeral: %v", err)
	}
	s.now = func() time.Time { return now }

	hTok := s.SignHostWithTTL("abc123", 60*time.Second)
	if role, pid, ok := s.VerifyAt(hTok, "ABC123", now.Add(59*time.Second)); !ok || role != RoleHost || pid != "" {
		t.Fatalf("host token valid before exp: got (%q, %q, %v)", role, pid, ok)
	}
	if _, _, ok := s.VerifyAt(hTok, "ABC123", now.Add(60*time.Second)); ok {
		t.Fatal("host token must fail at exact exp timestamp")
	}

	// Uppercase MAC rejected.
	lastPipe := strings.LastIndexByte(hTok, '|')
	upperTok := hTok[:lastPipe+1] + strings.ToUpper(hTok[lastPipe+1:])
	if _, _, ok := s.VerifyAt(upperTok, "ABC123", now); ok {
		t.Fatal("expected uppercase MAC signature to be rejected")
	}

	// Invalid room/player chars rejected.
	if s.SignPlayer("AB|123", "p1") != "" || s.SignPlayer("ABC123", "p|1") != "" || s.SignHost("AB\nCD1") != "" {
		t.Fatal("expected invalid token chars to be rejected")
	}

	// decodeStrictJSONObject edge cases.
	var dst struct {
		Name string `json:"name"`
	}
	canon := []string{"name"}
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"invalid_utf8", []byte{0xff, 0xfe}},
		{"array_not_object", []byte(`["a"]`)},
		{"duplicate_key", []byte(`{"name":"a","name":"b"}`)},
		{"non_canonical_case", []byte(`{"Name":"a"}`)},
		{"trailing_data", []byte(`{"name":"a"}{}`)},
		{"truncated", []byte(`{"name":"a"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := decodeStrictJSONObject(tc.raw, canon, &dst); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestAuthHardenR284ConcurrentOAuthIAPAndSessionRace(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	priv := r284ECKey(t)
	v := NewIAPVerifier(IAPConfig{
		Audience:    "/projects/1/global/backendServices/2",
		AdminEmails: map[string]struct{}{"admin@example.com": {}},
	})
	v.now = func() time.Time { return now }
	v.keys["k1"] = &priv.PublicKey
	v.fetchedAt = now

	tok := r284SignES256(t, priv,
		map[string]any{"alg": "ES256", "kid": "k1"},
		map[string]any{
			"iss": iapIssuer, "aud": v.cfg.Audience, "sub": "s1",
			"email": "admin@example.com", "iat": now.Unix() - 5, "exp": now.Unix() + 60,
		},
	)

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID: "cid", ClientSecret: "csec",
		AuthURL: "https://auth.example.invalid/auth", CookieKey: bytes.Repeat([]byte{7}, 32),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }

	s, err := NewSigner("session-secret-r284")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 25 {
				if _, err := v.VerifyToken(context.Background(), tok, now); err != nil {
					t.Errorf("VerifyToken failed: %v", err)
					return
				}
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
				g.HandleStart(nil)(w, req)
				if w.Code != http.StatusFound {
					t.Errorf("HandleStart status=%d", w.Code)
					return
				}
				pt := s.SignPlayer("R284AB", "p"+strconv.Itoa(i))
				if role, _, ok := s.VerifyAt(pt, "r284ab", now); !ok || role != RolePlayer {
					t.Errorf("VerifyAt failed: %q %v", role, ok)
					return
				}
			}
		}()
	}
	wg.Wait()
}
