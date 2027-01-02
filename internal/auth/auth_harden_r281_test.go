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
	"io"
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

type r281RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r281RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r281MakeECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate P-256 key: %v", err)
	}
	return k
}

func r281JWKJSON(kid string, pub *ecdsa.PublicKey) map[string]any {
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	return map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(x),
		"y":   base64.RawURLEncoding.EncodeToString(y),
	}
}

func r281SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, _ := json.Marshal(header)
	cb, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR281IAPFetchNilResponseBadURLAndKeyAmbiguity(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	privA := r281MakeECKey(t)
	privB := r281MakeECKey(t)

	// Nil (*http.Response, nil) handled cleanly without panic.
	vNilResp := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/demo",
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      "https://jwk.example.invalid/keys",
	})
	vNilResp.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, nil
		}),
	}
	if err := vNilResp.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "nil *Response") {
		t.Fatalf("expected nil response error from http.Client, got %v", err)
	}

	// Bad URL with control character fails http.NewRequestWithContext.
	vBadURL := NewIAPVerifier(IAPConfig{JWKURL: "https://jwk.example.invalid/\x7fkeys"})
	if err := vBadURL.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected bad JWKURL error")
	}

	// Oversized JWK body rejected.
	vBig := NewIAPVerifier(IAPConfig{JWKURL: "https://jwk.example.invalid/big"})
	vBig.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(strings.Repeat(" ", (1<<20)+1))),
				Header:     make(http.Header),
			}, nil
		}),
	}
	if err := vBig.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected too large error, got %v", err)
	}

	// Duplicate kid with identical coords retained; duplicate kid with different coords evicted as ambiguous;
	// enc/RS256/off-curve skipped.
	dupSame := r281JWKJSON("kid-same", &privA.PublicKey)
	dupAmbig1 := r281JWKJSON("kid-ambig", &privA.PublicKey)
	dupAmbig2 := r281JWKJSON("kid-ambig", &privB.PublicKey)
	badUse := r281JWKJSON("kid-enc", &privA.PublicKey)
	badUse["use"] = "enc"
	badAlg := r281JWKJSON("kid-rs", &privA.PublicKey)
	badAlg["alg"] = "RS256"
	offCurve := r281JWKJSON("kid-off", &privA.PublicKey)
	offCurve["x"] = base64.RawURLEncoding.EncodeToString(make([]byte, 32))
	jwksBody, _ := json.Marshal(map[string]any{
		"keys": []any{dupSame, dupSame, dupAmbig1, dupAmbig2, badUse, badAlg, offCurve},
	})

	proxySecret := []byte("r281-proxy-secret-value")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/demo",
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		JWKURL:            "https://jwk.example.invalid/keys",
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(string(jwksBody))),
				Header:     make(http.Header),
			}, nil
		}),
	}

	// Mutating caller slice after NewIAPVerifier must not affect verifier.
	proxySecret[0] ^= 0xff

	goodJWT := r281SignJWT(t, privA,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "sub-1", "email": "admin@example.com", "iat": now.Unix() - 10, "exp": now.Unix() + 60},
	)
	ambigJWT := r281SignJWT(t, privA,
		map[string]any{"alg": "ES256", "kid": "kid-ambig"},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "sub-1", "email": "admin@example.com", "iat": now.Unix() - 10, "exp": now.Unix() + 60},
	)

	// Empty first header + valid second header accepted; multiple non-empty rejected.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Add(IAPAssertionHeader, "   ")
	req.Header.Add(IAPAssertionHeader, goodJWT)
	ident, err := v.VerifyRequest(context.Background(), req)
	if err != nil || !ident.IsAdmin {
		t.Fatalf("expected valid admin identity, got ident=%+v err=%v", ident, err)
	}
	req.Header.Add(IAPAssertionHeader, goodJWT)
	if _, err := v.VerifyRequest(context.Background(), req); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected ErrIAPInvalidToken for duplicate direct headers, got %v", err)
	}
	if _, err := v.VerifyToken(context.Background(), ambigJWT, now); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("expected ErrIAPUnknownKey for ambiguous kid, got %v", err)
	}

	// Header crit and invalid nbf/email cases.
	critJWT := r281SignJWT(t, privA,
		map[string]any{"alg": "ES256", "kid": "kid-same", "crit": []string{"exp"}},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "sub-1", "email": "admin@example.com", "iat": now.Unix() - 10, "exp": now.Unix() + 60},
	)
	if _, err := v.VerifyToken(context.Background(), critJWT, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected crit header rejection, got %v", err)
	}
	nbfBadJWT := r281SignJWT(t, privA,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "sub-1", "email": "admin@example.com", "iat": now.Unix() - 10, "nbf": now.Unix() + 31, "exp": now.Unix() + 60},
	)
	if _, err := v.VerifyToken(context.Background(), nbfBadJWT, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected future nbf rejection, got %v", err)
	}
	tabEmailJWT := r281SignJWT(t, privA,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "sub-1", "email": "admin@example.com\t", "iat": now.Unix() - 10, "exp": now.Unix() + 60},
	)
	if _, err := v.VerifyToken(context.Background(), tabEmailJWT, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected tab email rejection, got %v", err)
	}

	// Singleflight caller cancel does not abort shared fetch, and panicking RoundTripper recovers cleanly.
	started := make(chan struct{})
	release := make(chan struct{})
	var fetchCalls atomic.Int32
	vSF := NewIAPVerifier(IAPConfig{JWKURL: "https://jwk.example.invalid/sf"})
	vSF.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			n := fetchCalls.Add(1)
			if n == 1 {
				close(started)
				<-release
				panic("boom-in-transport")
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(jwksBody))), Header: make(http.Header)}, nil
		}),
	}
	errCh := make(chan error, 2)
	go func() { errCh <- vSF.refreshKeys(context.Background()) }()
	<-started
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := vSF.refreshKeys(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled waiter error, got %v", err)
	}
	close(release)
	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("expected recovered panic error, got %v", err)
	}
	if err := vSF.refreshKeys(context.Background()); err != nil {
		t.Fatalf("expected subsequent refresh to succeed after panic recovery, got %v", err)
	}
}

func TestAuthHardenR281GoogleOAuthHostSanitizeAADAndCallbackEdges(t *testing.T) {
	// sanitizeHostHeader boundaries.
	for _, good := range []string{"example.com", "example.com:8443", "[::1]:8080", "a.example.com, b.example.com"} {
		if got := sanitizeHostHeader(good); got == "" {
			t.Fatalf("expected sanitizeHostHeader(%q) to succeed", good)
		}
	}
	for _, bad := range []string{"", "example.com:080", "example.com:0", "example.com:65536", "example.com:", ",example.com", "u@example.com", "example.com/path", "example.com;x", "bad\u200bhost", strings.Repeat("a", 254)} {
		if got := sanitizeHostHeader(bad); got != "" {
			t.Fatalf("expected sanitizeHostHeader(%q) empty, got %q", bad, got)
		}
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	var revoked atomic.Int32
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r281",
		ClientSecret: "secret-r281",
		AuthURL:      "https://auth.example.invalid/authorize",
		TokenURL:     "https://token.example.invalid/token",
		UserInfoURL:  "https://user.example.invalid/info",
		RevokeURL:    "https://revoke.example.invalid/revoke",
		CookieKey:    []byte("r281-oauth-master-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	// Untrusted RemoteAddr ignores X-Forwarded-Host and X-Forwarded-Proto.
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://app.example.com/start", nil)
	reqUntrusted.RemoteAddr = "203.0.113.10:1234"
	reqUntrusted.Header.Set("X-Forwarded-Host", "evil.example.net")
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := oauth.redirectURL(reqUntrusted); got != "http://app.example.com/api/oauth/google/callback" {
		t.Fatalf("untrusted redirectURL leaked forwarded headers: %q", got)
	}

	// openJSONWithAAD rejects wrong AAD, padding, whitespace, oversize, and short ciphertext.
	sealedState, err := oauth.sealJSONWithAAD(map[string]string{"ok": "1"}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	var dst map[string]string
	if err := oauth.openJSONWithAAD(sealedState, &dst, oauthAADSession); err == nil {
		t.Fatal("expected AAD mismatch rejection")
	}
	for _, bad := range []string{"", sealedState + "=", " " + sealedState, strings.Repeat("a", maxOAuthCookieLen+1), "AAAA"} {
		if err := oauth.openJSONWithAAD(bad, &dst, oauthAADState); err == nil {
			t.Fatalf("expected openJSONWithAAD rejection for %q", bad[:min(len(bad), 12)])
		}
	}

	// Callback token exchange with nonce mismatch triggers revoke.
	oauth.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "token.example.invalid":
				idTok := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." +
					base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`)) + ".sig"
				b, _ := json.Marshal(map[string]any{
					"access_token": "tok-r281-dummy",
					"expires_in":   60,
					"token_type":   "Bearer",
					"id_token":     idTok,
				})
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
			case "revoke.example.invalid":
				revoked.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"email":"user@example.com","email_verified":false}`)), Header: make(http.Header)}, nil
			}
		}),
	}
	makeStateCookie := func(nonce string, exp int64) *http.Cookie {
		val, err := oauth.sealJSONWithAAD(oauthStatePayload{
			State:        "st-r281",
			Nonce:        nonce,
			CodeVerifier: "ver-r281",
			ReturnTo:     "/host",
			ExpiresAt:    exp,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		return &http.Cookie{Name: oauthStateCookieName, Value: val}
	}

	cb := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=st-r281&code=code-1", nil)
	cb.AddCookie(makeStateCookie("expected-nonce", now.Unix()+60))
	rec := httptest.NewRecorder()
	oauth.HandleCallback(nil)(rec, cb)
	if loc := rec.Header().Get("Location"); loc != "/host?oauth_error=nonce_mismatch" {
		t.Fatalf("expected nonce_mismatch redirect, got %q", loc)
	}
	if revoked.Load() != 1 {
		t.Fatalf("expected token revoke on nonce mismatch, got %d", revoked.Load())
	}

	// Duplicate state param and unsafe error param sanitization.
	cbDup := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=st-r281&state=st-r281&code=c1", nil)
	cbDup.AddCookie(makeStateCookie("", now.Unix()+60))
	recDup := httptest.NewRecorder()
	oauth.HandleCallback(nil)(recDup, cbDup)
	if loc := recDup.Header().Get("Location"); loc != "/host?oauth_error=state_mismatch" {
		t.Fatalf("expected state_mismatch on duplicate state, got %q", loc)
	}

	cbErr := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=st-r281&error="+url.QueryEscape("bad<script>"), nil)
	cbErr.AddCookie(makeStateCookie("", now.Unix()+60))
	recErr := httptest.NewRecorder()
	oauth.HandleCallback(nil)(recErr, cbErr)
	if loc := recErr.Header().Get("Location"); loc != "/host?oauth_error=oauth_error" {
		t.Fatalf("expected sanitized oauth_error redirect, got %q", loc)
	}

	// Successful callback with expires_in=60 normalized to MaxAge=3600.
	oauth.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "token.example.invalid" {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"access_token":"tok-r281-ok","expires_in":60,"token_type":"Bearer"}`)), Header: make(http.Header)}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"email":"host@example.com","email_verified":true}`)), Header: make(http.Header)}, nil
		}),
	}
	cbOK := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=st-r281&code=c1", nil)
	cbOK.AddCookie(makeStateCookie("", now.Unix()+60))
	recOK := httptest.NewRecorder()
	oauth.HandleCallback(nil)(recOK, cbOK)
	if loc := recOK.Header().Get("Location"); loc != "/host?oauth=connected" {
		t.Fatalf("expected connected redirect, got %q", loc)
	}
	var sessCookie *http.Cookie
	for _, c := range recOK.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil || sessCookie.MaxAge != 3600 {
		t.Fatalf("expected MaxAge=3600 for expires_in=60, got %+v", sessCookie)
	}

	// HandleDisconnect revokes valid cookie and clears corrupted cookie safely.
	revoked.Store(0)
	oauth.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			revoked.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
		}),
	}
	disc := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	disc.AddCookie(sessCookie)
	recDisc := httptest.NewRecorder()
	oauth.HandleDisconnect()(recDisc, disc)
	if recDisc.Code != http.StatusOK || revoked.Load() != 1 {
		t.Fatalf("expected disconnect 200 with 1 revoke, got code=%d revoked=%d", recDisc.Code, revoked.Load())
	}
	discBad := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
	discBad.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "corrupt"})
	recDiscBad := httptest.NewRecorder()
	oauth.HandleDisconnect()(recDiscBad, discBad)
	if recDiscBad.Code != http.StatusOK || revoked.Load() != 1 {
		t.Fatalf("corrupt cookie must not trigger revoke: code=%d revoked=%d", recDiscBad.Code, revoked.Load())
	}
}

func TestAuthHardenR281SessionSignerStrictJSONAndSubkeyIsolation(t *testing.T) {
	// decodeStrictJSONObject rejections.
	for _, bad := range []string{
		`[]`,
		`{"a":1,"a":2}`,
		`{"Email":"x@example.com"}`,
		`{"email":"x@example.com"}{}`,
		"{\"email\":\"\xff\"}",
	} {
		var dst map[string]any
		if err := decodeStrictJSONObject([]byte(bad), []string{"email"}, &dst); err == nil {
			t.Fatalf("expected decodeStrictJSONObject rejection for %q", bad)
		}
	}

	now := time.Unix(1_800_000_000, 0).UTC()
	s, err := NewSigner("r281-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return now }

	// Leading-zero exp, uppercase MAC, and exact expiry boundary.
	hTok := s.SignHostWithTTL("ROOM1", 60*time.Second)
	if _, _, ok := s.VerifyAt(hTok, "ROOM1", now.Add(60*time.Second)); ok {
		t.Fatal("expected exact expiry boundary rejected")
	}
	if _, _, ok := s.VerifyAt(hTok, "ROOM1", now.Add(59*time.Second)); !ok {
		t.Fatal("expected token valid 1s before expiry")
	}
	parts := strings.Split(hTok, "|")
	upperMAC := parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + strings.ToUpper(parts[3])
	if _, _, ok := s.VerifyAt(upperMAC, "ROOM1", now); ok {
		t.Fatal("expected uppercase hex MAC rejected")
	}
	leadZeroExp := "h|ROOM1|0" + strconv.FormatInt(now.Unix()+60, 10) + "|" + s.macHex("h|ROOM1|0"+strconv.FormatInt(now.Unix()+60, 10))
	if _, _, ok := s.VerifyAt(leadZeroExp, "ROOM1", now); ok {
		t.Fatal("expected leading-zero exp rejected")
	}

	// Unicode room aliasing rejected.
	if _, _, ok := s.VerifyAt(s.SignHost("ROOM1"), "R\u0131OM1", now); ok {
		t.Fatal("dotless-i room aliasing must fail")
	}
	if got := asciiToUpper("r\u017foom\u00df"); got != "R\u017fOOM\u00df" {
		t.Fatalf("asciiToUpper folded non-ASCII: %q", got)
	}
	// Kelvin sign email aliasing rejected.
	admins := ParseAdminEmails("k@example.com")
	if _, ok := admins[asciiToLower("\u212a@example.com")]; ok {
		t.Fatal("Kelvin sign must not alias ASCII k")
	}

	// IsTrustedProxyAddr exact CGNAT boundaries and IPv4-mapped IPv6.
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"100.63.255.255:443", false},
		{"100.64.0.0:443", true},
		{"100.127.255.255:443", true},
		{"100.128.0.0:443", false},
		{"[::ffff:127.0.0.1]:443", true},
		{"[::ffff:93.184.216.34]:443", false},
	} {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Fatalf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}

	// Subkey domain separation.
	master := []byte("r281-master")
	k1 := DeriveSubkey(master, subkeyLabelSessionHMAC)
	k2 := DeriveSubkey(master, subkeyLabelProxyHMAC)
	k3 := DeriveSubkey(master, subkeyLabelOAuthAESGCM)
	k4 := s.KeyMaterial()
	if string(k1) == string(k2) || string(k2) == string(k3) || string(k1) == string(k4) {
		t.Fatal("expected distinct domain-separated subkeys")
	}

	// SetHostCookie / SetPlayerCookie with nil ResponseWriter are safe no-ops.
	SetHostCookie(nil, nil, hTok)
	SetPlayerCookie(nil, nil, s.SignPlayer("ROOM1", "p1"))
}

func TestAuthHardenR281ConcurrentIAPSingleflightOAuthAndSignerRace(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	priv := r281MakeECKey(t)
	jwksBody, _ := json.Marshal(map[string]any{"keys": []any{r281JWKJSON("k1", &priv.PublicKey)}})
	jwtTok := r281SignJWT(t, priv,
		map[string]any{"alg": "ES256", "kid": "k1"},
		map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/demo", "sub": "s1", "email": "admin@example.com", "iat": now.Unix() - 5, "exp": now.Unix() + 120},
	)

	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/demo",
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		JWKURL:            "https://jwk.example.invalid/keys",
		ProxySharedSecret: []byte("r281-race-proxy"),
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(jwksBody))), Header: make(http.Header)}, nil
		}),
	}

	oauth, _ := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      "https://auth.example.invalid/auth",
		CookieKey:    []byte("r281-race-oauth"),
	})
	oauth.now = func() time.Time { return now }
	s, _ := NewSigner("r281-race-signer")
	s.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(IAPAssertionHeader, jwtTok)
				if _, err := v.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("concurrent VerifyRequest failed: %v", err)
				}
				rec := httptest.NewRecorder()
				oauth.HandleStart(nil)(rec, httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil))
				tok := s.SignPlayer("ROOM9", "p"+strconv.Itoa(id))
				if role, _, ok := s.VerifyAt(tok, "ROOM9", now); !ok || role != RolePlayer {
					t.Errorf("concurrent VerifyAt failed: role=%s ok=%v", role, ok)
				}
			}
		}(g)
	}
	wg.Wait()
}
