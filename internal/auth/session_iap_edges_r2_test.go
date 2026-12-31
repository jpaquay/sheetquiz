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
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func edgesR2ES256Key(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	return priv
}

func edgesR2SignJWT(tb testing.TB, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	tb.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		tb.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		tb.Fatalf("marshal claims: %v", err)
	}
	input := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		tb.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func edgesR2JWKJSON(tb testing.TB, kid string, pub *ecdsa.PublicKey) string {
	tb.Helper()
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	b, err := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(x),
				"y":   base64.RawURLEncoding.EncodeToString(y),
			},
		},
	})
	if err != nil {
		tb.Fatalf("marshal jwks: %v", err)
	}
	return string(b)
}

func edgesR2SeededIAP(priv *ecdsa.PrivateKey, kid, audience string, admins []string, proxySecret []byte, now time.Time) *IAPVerifier {
	adminSet := make(map[string]struct{}, len(admins))
	for _, a := range admins {
		adminSet[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
	}
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          audience,
		AdminEmails:       adminSet,
		JWKURL:            "https://jwks.example.test/keys",
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return now }
	v.mu.Lock()
	v.keys[kid] = &priv.PublicKey
	v.fetchedAt = now
	v.mu.Unlock()
	return v
}

func TestSessionEdgesR2NilReceiverZeroSecretAndUnicodeBoundaries(t *testing.T) {
	base := time.Date(2026, 8, 1, 9, 30, 0, 0, time.UTC)

	// Nil and zero-value Signer fail closed on every method.
	var nilSigner *Signer
	if nilSigner.SignHost("AB12") != "" ||
		nilSigner.SignHostWithTTL("AB12", time.Minute) != "" ||
		nilSigner.SignPlayer("AB12", "p1") != "" ||
		nilSigner.SignPlayerWithTTL("AB12", "p1", time.Minute) != "" ||
		nilSigner.KeyMaterial() != nil {
		t.Fatal("nil Signer must return empty values")
	}
	if role, pid, ok := nilSigner.Verify("h|AB12|1|aa", "AB12"); ok || role != "" || pid != "" {
		t.Fatal("nil Signer Verify must fail closed")
	}
	if role, pid, ok := nilSigner.VerifyAt("h|AB12|1|aa", "AB12", base); ok || role != "" || pid != "" {
		t.Fatal("nil Signer VerifyAt must fail closed")
	}

	emptySigner := &Signer{}
	if emptySigner.SignHost("AB12") != "" ||
		emptySigner.SignPlayer("AB12", "p1") != "" ||
		emptySigner.KeyMaterial() != nil {
		t.Fatal("zero-value Signer must fail closed")
	}
	if _, _, ok := emptySigner.VerifyAt("h|AB12|9999999999|aa", "AB12", base); ok {
		t.Fatal("zero-value Signer VerifyAt must fail closed")
	}

	s, err := NewSigner("synthetic-edges-r2-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	// Exact maxSessionTokenLen (512) succeeds; 513 returns empty.
	expStr := strconv.FormatInt(base.Add(time.Hour).Unix(), 10)
	// Format: "h|" + room + "|" + exp + "|" + 64-char hex mac
	hostRoomLen := maxSessionTokenLen - (2 + 1 + len(expStr) + 1 + 64)
	hostRoom512 := strings.Repeat("R", hostRoomLen)
	hostTok512 := s.SignHostWithTTL(hostRoom512, time.Hour)
	if len(hostTok512) != maxSessionTokenLen {
		t.Fatalf("hostTok512 len = %d, want %d", len(hostTok512), maxSessionTokenLen)
	}
	if role, _, ok := s.VerifyAt(hostTok512, hostRoom512, base); !ok || role != RoleHost {
		t.Fatalf("expected exact 512-byte host token valid, got role=%q ok=%v", role, ok)
	}
	if got := s.SignHostWithTTL(hostRoom512+"X", time.Hour); got != "" {
		t.Fatalf("expected 513-byte host token rejected, got len=%d", len(got))
	}

	// Format: "p|" + room + "|" + playerID + "|" + exp + "|" + 64-char hex mac
	playerIDLen := maxSessionTokenLen - (2 + 4 + 1 + 1 + len(expStr) + 1 + 64)
	playerID512 := strings.Repeat("p", playerIDLen)
	playerTok512 := s.SignPlayerWithTTL("ROOM", playerID512, time.Hour)
	if len(playerTok512) != maxSessionTokenLen {
		t.Fatalf("playerTok512 len = %d, want %d", len(playerTok512), maxSessionTokenLen)
	}
	if role, pid, ok := s.VerifyAt(playerTok512, "ROOM", base); !ok || role != RolePlayer || pid != playerID512 {
		t.Fatalf("expected exact 512-byte player token valid, got role=%q ok=%v", role, ok)
	}
	if got := s.SignPlayerWithTTL("ROOM", playerID512+"x", time.Hour); got != "" {
		t.Fatalf("expected 513-byte player token rejected, got len=%d", len(got))
	}
	if _, _, ok := s.VerifyAt(hostTok512+" ", hostRoom512, base); ok {
		t.Fatal("VerifyAt must reject token exceeding maxSessionTokenLen even before TrimSpace")
	}

	// Epoch <= 0 expiry fails closed.
	sEpoch := &Signer{secret: s.secret, sessionKey: s.sessionKey, ttl: 10 * time.Second, now: func() time.Time { return time.Unix(-10, 0).UTC() }}
	if sEpoch.SignHost("AB12") != "" || sEpoch.SignPlayer("AB12", "p1") != "" {
		t.Fatal("expected empty token when exp <= 0")
	}

	// Unicode spaces/controls and delimiters are rejected.
	for _, bad := range []string{"A\u00a0B", "A\u0085B", "A\x7fB", "A\x1fB", "A|B", "A\tB", "A\rB", "A\nB"} {
		if s.SignHost(bad) != "" {
			t.Errorf("SignHost accepted invalid room %q", bad)
		}
		if s.SignPlayer("AB12", bad) != "" {
			t.Errorf("SignPlayer accepted invalid playerID %q", bad)
		}
	}
	if s.SignPlayer("AB12", " p1 ") != "" {
		t.Fatal("SignPlayer must reject leading/trailing space in playerID")
	}

	// Empty playerID and zero/negative exp segments rejected.
	emptyPIDPayload := "p|AB12||" + expStr
	if _, _, ok := s.VerifyAt(emptyPIDPayload+"|"+s.macHex(emptyPIDPayload), "AB12", base); ok {
		t.Fatal("VerifyAt must reject empty playerID")
	}
	zeroExpPayload := "h|AB12|0"
	if _, _, ok := s.VerifyAt(zeroExpPayload+"|"+s.macHex(zeroExpPayload), "AB12", base); ok {
		t.Fatal("VerifyAt must reject exp == 0")
	}
	negExpPayload := "h|AB12|-10"
	if _, _, ok := s.VerifyAt(negExpPayload+"|"+s.macHex(negExpPayload), "AB12", base); ok {
		t.Fatal("VerifyAt must reject negative exp")
	}

	// KeyMaterial returns a fresh independent copy.
	km1 := s.KeyMaterial()
	km2 := s.KeyMaterial()
	if !bytes.Equal(km1, km2) {
		t.Fatal("KeyMaterial must be deterministic")
	}
	km1[0] ^= 0xff
	if bytes.Equal(km1, s.KeyMaterial()) {
		t.Fatal("mutating returned KeyMaterial slice must not affect subsequent calls")
	}

	// Cookie attributes and IsHTTPS edge cases.
	recTLS := httptest.NewRecorder()
	reqTLS := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
	reqTLS.TLS = &tls.ConnectionState{}
	SetHostCookie(recTLS, reqTLS, "tok-host")
	cookies := recTLS.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != HostCookieName || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != "/" || cookies[0].MaxAge != 86400 {
		t.Fatalf("unexpected host cookie: %+v", cookies)
	}

	recPlayer := httptest.NewRecorder()
	SetPlayerCookie(recPlayer, nil, "tok-player")
	pCookies := recPlayer.Result().Cookies()
	if len(pCookies) != 1 || pCookies[0].Name != PlayerCookieName || !pCookies[0].HttpOnly || pCookies[0].Secure {
		t.Fatalf("unexpected player cookie for nil request: %+v", pCookies)
	}

	reqMultiProto := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil)
	reqMultiProto.RemoteAddr = "[::ffff:127.0.0.1]:8080"
	reqMultiProto.Header.Set("X-Forwarded-Proto", "HTTPS, http")
	if !IsHTTPS(reqMultiProto) {
		t.Fatal("expected IsHTTPS true for trusted IPv4-mapped loopback with HTTPS, http")
	}
	reqMultiProto.Header.Set("X-Forwarded-Proto", "http, https")
	if IsHTTPS(reqMultiProto) {
		t.Fatal("expected IsHTTPS false when first X-Forwarded-Proto hop is http")
	}

	// IPv4-mapped IPv6 and multicast boundary cases.
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"::ffff:127.0.0.1:8080", false}, // Missing brackets => SplitHostPort fails => ParseIP fails
		{"[::ffff:127.0.0.1]:8080", true},
		{"[::ffff:10.1.2.3]:443", true},
		{"[::ffff:100.64.0.1]:443", true},
		{"[::ffff:100.128.0.1]:443", false},
		{"[::ffff:203.0.113.10]:443", false},
		{"[::1]", false}, // brackets without port fail ParseIP
		{"224.0.0.1", false},
		{"ff02::1", false},
	} {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestSessionEdgesR2ConcurrentSignVerifyRace(t *testing.T) {
	base := time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC)
	s, err := NewSigner("synthetic-concurrent-session-key")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	const goroutines = 12
	const iters = 100
	errCh := make(chan error, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			defer wg.Done()
			room := "RM" + strconv.Itoa(id)
			pid := "player-" + strconv.Itoa(id)
			for i := 0; i < iters; i++ {
				hTok := s.SignHostWithTTL(room, time.Minute)
				if role, _, ok := s.VerifyAt(hTok, strings.ToLower(room), base.Add(59*time.Second)); !ok || role != RoleHost {
					errCh <- errors.New("host verify failed inside ttl")
					return
				}
				if _, _, ok := s.VerifyAt(hTok, room, base.Add(time.Minute)); ok {
					errCh <- errors.New("host verify succeeded at exp")
					return
				}
				pTok := s.SignPlayerWithTTL(room, pid, time.Minute)
				if role, gotPID, ok := s.VerifyAt(pTok, room, base); !ok || role != RolePlayer || gotPID != pid {
					errCh <- errors.New("player verify failed")
					return
				}
				if len(s.KeyMaterial()) != sha256.Size {
					errCh <- errors.New("unexpected KeyMaterial length")
					return
				}
				_ = IsTrustedProxyAddr("[::ffff:10.0.0.1]:8080")
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatal(e)
	}
}

func TestIAPEdgesR2VerifyTokenAndRequestDeepPaths(t *testing.T) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	priv := edgesR2ES256Key(t)
	kid := "edges-kid-1"
	audList := "/projects/1/global/backendServices/10, /projects/2/global/backendServices/20"
	proxySecret := []byte("synthetic-edges-proxy-secret-001")
	ctx := context.Background()

	// NewIAPVerifier copies AdminEmails and ProxySharedSecret defensively and defaults JWKURL.
	srcAdmins := map[string]struct{}{"  Admin@Example.Test ": {}}
	srcSecret := append([]byte(nil), proxySecret...)
	vCopy := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          audList,
		AdminEmails:       srcAdmins,
		ProxySharedSecret: srcSecret,
	})
	if vCopy.cfg.JWKURL != DefaultIAPJWKURL {
		t.Fatalf("default JWKURL = %q, want %q", vCopy.cfg.JWKURL, DefaultIAPJWKURL)
	}
	if !vCopy.Required() || !vCopy.IsAllowedEmail("admin@example.test") {
		t.Fatal("expected normalized admin allowlist and Required=true")
	}
	delete(srcAdmins, "  Admin@Example.Test ")
	srcSecret[0] ^= 0xff
	if !vCopy.IsAllowedEmail("admin@example.test") {
		t.Fatal("mutating caller AdminEmails map affected verifier")
	}
	jwtForSecret := "hdr.pay.sig"
	att := SignProxyAssertion(proxySecret, jwtForSecret, now)
	if !verifyProxyAssertionWithKey(vCopy.proxyKey, jwtForSecret, att, now) {
		t.Fatal("mutating caller ProxySharedSecret affected verifier")
	}

	v := edgesR2SeededIAP(priv, kid, audList, []string{"admin@example.test"}, proxySecret, now)
	makeTok := func(hdr, claims map[string]any) string {
		if hdr == nil {
			hdr = map[string]any{"alg": "ES256", "kid": kid}
		}
		return edgesR2SignJWT(t, priv, hdr, claims)
	}
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/2/global/backendServices/20",
			"sub":   "accounts.google.com:42",
			"email": "  Admin@Example.Test ",
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 300,
		}
	}
	validTok := makeTok(nil, baseClaims())

	// VerifyRequest edge paths.
	if _, err := v.VerifyRequest(ctx, nil); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("nil request err = %v, want ErrIAPMissingHeader", err)
	}

	// Duplicate non-empty direct assertion headers rejected; blank + single accepted.
	reqDup := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqDup.Header.Add(IAPAssertionHeader, validTok)
	reqDup.Header.Add(IAPAssertionHeader, validTok)
	if _, err := v.VerifyRequest(ctx, reqDup); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("duplicate IAP header err = %v, want ErrIAPInvalidToken", err)
	}
	reqBlankPlusOne := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqBlankPlusOne.Header.Add(IAPAssertionHeader, "   ")
	reqBlankPlusOne.Header.Add(IAPAssertionHeader, validTok)
	if id, err := v.VerifyRequest(ctx, reqBlankPlusOne); err != nil || id == nil || id.Email != "admin@example.test" || !id.IsAdmin {
		t.Fatalf("blank+single IAP header got (%+v, %v)", id, err)
	}

	// Direct valid header takes precedence over bogus proxy headers.
	reqPrecedence := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqPrecedence.Header.Set(IAPAssertionHeader, validTok)
	reqPrecedence.Header.Set(ProxyIAPAssertionHeader, "bogus.jwt")
	reqPrecedence.Header.Set(ProxyAuthHeader, "bogus.auth")
	if id, err := v.VerifyRequest(ctx, reqPrecedence); err != nil || !id.IsAdmin {
		t.Fatalf("direct header precedence failed: (%+v, %v)", id, err)
	}

	// Proxy header smuggling & partial pairs.
	reqDupProxy := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqDupProxy.Header.Add(ProxyIAPAssertionHeader, validTok)
	reqDupProxy.Header.Add(ProxyIAPAssertionHeader, validTok)
	reqDupProxy.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, validTok, now))
	if _, err := v.VerifyRequest(ctx, reqDupProxy); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("duplicate proxy jwt err = %v, want ErrIAPInvalidProxyAuth", err)
	}

	reqOnlyProxyJWT := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqOnlyProxyJWT.Header.Set(ProxyIAPAssertionHeader, validTok)
	if _, err := v.VerifyRequest(ctx, reqOnlyProxyJWT); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("partial proxy headers err = %v, want ErrIAPMissingHeader", err)
	}

	reqBadProxyAuth := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqBadProxyAuth.Header.Set(ProxyIAPAssertionHeader, validTok)
	reqBadProxyAuth.Header.Set(ProxyAuthHeader, SignProxyAssertion([]byte("wrong-secret"), validTok, now))
	if _, err := v.VerifyRequest(ctx, reqBadProxyAuth); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("bad proxy auth err = %v, want ErrIAPInvalidProxyAuth", err)
	}

	reqGoodProxy := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqGoodProxy.Header.Set(ProxyIAPAssertionHeader, validTok)
	reqGoodProxy.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, validTok, now))
	if id, err := v.VerifyRequest(ctx, reqGoodProxy); err != nil || !id.IsAdmin {
		t.Fatalf("valid proxy request failed: (%+v, %v)", id, err)
	}

	// Empty proxy secret ignores proxy headers entirely.
	vNoProxy := edgesR2SeededIAP(priv, kid, audList, []string{"admin@example.test"}, nil, now)
	if _, err := vNoProxy.VerifyRequest(ctx, reqGoodProxy); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("no-proxy verifier err = %v, want ErrIAPMissingHeader", err)
	}

	// VerifyToken header/claim/skew boundaries.
	kid128 := strings.Repeat("k", maxIAPKidLen)
	v.mu.Lock()
	v.keys[kid128] = &priv.PublicKey
	v.mu.Unlock()
	if _, err := v.VerifyToken(ctx, makeTok(map[string]any{"alg": "ES256", "kid": kid128}, baseClaims()), now); err != nil {
		t.Fatalf("expected 128-byte kid accepted, got %v", err)
	}

	invalidCases := []struct {
		name string
		tok  string
		want error
	}{
		{"crit_header", makeTok(map[string]any{"alg": "ES256", "kid": kid, "crit": []string{"exp"}}, baseClaims()), ErrIAPInvalidToken},
		{"alg_none", makeTok(map[string]any{"alg": "none", "kid": kid}, baseClaims()), ErrIAPInvalidToken},
		{"alg_rs256", makeTok(map[string]any{"alg": "RS256", "kid": kid}, baseClaims()), ErrIAPInvalidToken},
		{"kid_empty", makeTok(map[string]any{"alg": "ES256", "kid": ""}, baseClaims()), ErrIAPInvalidToken},
		{"kid_129", makeTok(map[string]any{"alg": "ES256", "kid": kid128 + "x"}, baseClaims()), ErrIAPInvalidToken},
		{"kid_space", makeTok(map[string]any{"alg": "ES256", "kid": "bad kid"}, baseClaims()), ErrIAPInvalidToken},
		{"kid_ctrl", makeTok(map[string]any{"alg": "ES256", "kid": "bad\x01kid"}, baseClaims()), ErrIAPInvalidToken},
		{"bad_sig_len_63", func() string {
			p := strings.Split(validTok, ".")
			return p[0] + "." + p[1] + "." + base64.RawURLEncoding.EncodeToString(make([]byte, 63))
		}(), ErrIAPInvalidToken},
		{"wrong_iss", func() string {
			c := baseClaims()
			c["iss"] = "https://accounts.google.com"
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"wrong_aud", func() string {
			c := baseClaims()
			c["aud"] = "/projects/999/global/backendServices/999"
			return makeTok(nil, c)
		}(), ErrIAPInvalidAudience},
		{"exp_at_minus_30_skew", func() string {
			c := baseClaims()
			c["iat"] = now.Unix() - 100
			c["exp"] = now.Unix() - 30
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"iat_at_plus_31_skew", func() string {
			c := baseClaims()
			c["iat"] = now.Unix() + 31
			c["exp"] = now.Unix() + 300
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"exp_equals_iat", func() string {
			c := baseClaims()
			c["iat"] = now.Unix()
			c["exp"] = now.Unix()
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"nbf_negative", func() string {
			c := baseClaims()
			c["nbf"] = -1
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"nbf_at_plus_31_skew", func() string {
			c := baseClaims()
			c["nbf"] = now.Unix() + 31
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"nbf_equals_exp", func() string {
			c := baseClaims()
			c["nbf"] = now.Unix() + 30
			c["exp"] = now.Unix() + 30
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"email_ctrl", func() string {
			c := baseClaims()
			c["email"] = "admin\x00@example.test"
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
		{"sub_ctrl", func() string {
			c := baseClaims()
			c["sub"] = "sub\n1"
			return makeTok(nil, c)
		}(), ErrIAPInvalidToken},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := v.VerifyToken(ctx, tc.tok, now); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}

	// Exact accepted skew boundaries: exp=now-29, iat=now+30, nbf=now+30.
	cExpEdge := baseClaims()
	cExpEdge["iat"] = now.Unix() - 100
	cExpEdge["exp"] = now.Unix() - 29
	if _, err := v.VerifyToken(ctx, makeTok(nil, cExpEdge), now); err != nil {
		t.Fatalf("expected exp=now-29 accepted, got %v", err)
	}
	cFutureEdge := baseClaims()
	cFutureEdge["iat"] = now.Unix() + 30
	cFutureEdge["nbf"] = now.Unix() + 30
	cFutureEdge["exp"] = now.Unix() + 31
	if _, err := v.VerifyToken(ctx, makeTok(nil, cFutureEdge), now); err != nil {
		t.Fatalf("expected iat/nbf=now+30 accepted, got %v", err)
	}

	// Unauthorized email returns populated non-admin identity with ErrIAPUnauthorized.
	cUnauth := baseClaims()
	cUnauth["email"] = "  Other@Example.Test "
	id, err := v.VerifyToken(ctx, makeTok(nil, cUnauth), now)
	if !errors.Is(err, ErrIAPUnauthorized) || id == nil || id.IsAdmin || id.Email != "other@example.test" || id.Subject != "accounts.google.com:42" {
		t.Fatalf("unauthorized got (%+v, %v)", id, err)
	}
}

func TestIAPEdgesR2JWKFetchFilteringAndCooldownRace(t *testing.T) {
	t.Run("redirect blocked, filtering skips invalid keys, and stale cache preserved", func(t *testing.T) {
		now := time.Date(2026, 8, 1, 14, 0, 0, 0, time.UTC)
		priv := edgesR2ES256Key(t)
		x := make([]byte, 32)
		y := make([]byte, 32)
		priv.PublicKey.X.FillBytes(x)
		priv.PublicKey.Y.FillBytes(y)

		var calls atomic.Int32
		mixedJWKS, _ := json.Marshal(map[string]any{
			"keys": []map[string]any{
				{"kid": "rsa", "kty": "RSA", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "p384", "kty": "EC", "crv": "P-384", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "enc", "kty": "EC", "crv": "P-256", "use": "enc", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "badalg", "kty": "EC", "crv": "P-256", "alg": "RS256", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "bad kid", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "longx", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(make([]byte, 33)), "y": base64.RawURLEncoding.EncodeToString(y)},
				{"kid": "offcurve", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString([]byte{1}), "y": base64.RawURLEncoding.EncodeToString([]byte{1})},
				{"kid": "good-no-use-alg", "kty": "EC", "crv": "P-256", "x": base64.RawURLEncoding.EncodeToString(x), "y": base64.RawURLEncoding.EncodeToString(y)},
			},
		})

		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/global/backendServices/1",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return now }
		v.httpClient = &http.Client{
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch calls.Add(1) {
				case 1:
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"https://evil.example.test/jwks"}},
						Body:       io.NopCloser(strings.NewReader("")),
					}, nil
				case 2:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader("{bad-json")),
					}, nil
				case 3:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"keys":[{"kid":"only-rsa","kty":"RSA"}]}`)),
					}, nil
				case 4:
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"application/json"}},
						Body:       io.NopCloser(bytes.NewReader(mixedJWKS)),
					}, nil
				default:
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Body:       io.NopCloser(strings.NewReader("boom")),
					}, nil
				}
			}),
		}

		ctx := context.Background()
		if _, err := v.getKey(ctx, "good-no-use-alg"); err == nil || !strings.Contains(err.Error(), "302") {
			t.Fatalf("expected 302 non-followed redirect error, got %v", err)
		}
		if _, err := v.getKey(ctx, "good-no-use-alg"); err == nil || !strings.Contains(err.Error(), "decode IAP JWKs") {
			t.Fatalf("expected decode error, got %v", err)
		}
		if _, err := v.getKey(ctx, "good-no-use-alg"); err == nil || !strings.Contains(err.Error(), "no valid P-256 keys") {
			t.Fatalf("expected empty valid keys error, got %v", err)
		}
		if _, err := v.getKey(ctx, "good-no-use-alg"); err != nil {
			t.Fatalf("expected valid key after filtering, got %v", err)
		}
		if _, err := v.getKey(ctx, "offcurve"); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("expected skipped offcurve key to return ErrIAPUnknownKey, got %v", err)
		}
		// Cooldown prevents extra fetch when keys exist and clock has not advanced.
		if got := calls.Load(); got != 4 {
			t.Fatalf("expected cooldown to keep fetch count at 4, got %d", got)
		}

		// Advance past cache TTL and cooldown: 500 error must fall back to stale cached key.
		now = now.Add(jwkCacheTTL + time.Second)
		if key, err := v.getKey(ctx, "good-no-use-alg"); err != nil || key == nil {
			t.Fatalf("expected stale cached key fallback on 500, got (%v, %v)", key, err)
		}
		if got := calls.Load(); got != 5 {
			t.Fatalf("expected 5th fetch after TTL expiry, got %d", got)
		}
	})

	t.Run("singleflight waiter cancellation and concurrent cooldown race", func(t *testing.T) {
		var clockUnix atomic.Int64
		start := time.Date(2026, 8, 1, 15, 0, 0, 0, time.UTC)
		clockUnix.Store(start.Unix())

		priv1 := edgesR2ES256Key(t)
		priv2 := edgesR2ES256Key(t)
		jwk1 := edgesR2JWKJSON(t, "k1", &priv1.PublicKey)
		jwk2 := edgesR2JWKJSON(t, "k2", &priv2.PublicKey)

		entered := make(chan struct{})
		release := make(chan struct{})
		var fetchCount atomic.Int32

		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/global/backendServices/1",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return time.Unix(clockUnix.Load(), 0).UTC() }
		v.httpClient = &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				n := fetchCount.Add(1)
				if n == 1 {
					close(entered)
					<-release
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(jwk1)),
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(jwk2)),
				}, nil
			}),
		}

		// Primary fetch blocks at gate; second caller cancels its own context without aborting primary.
		primaryErr := make(chan error, 1)
		go func() {
			_, err := v.getKey(context.Background(), "k1")
			primaryErr <- err
		}()
		<-entered

		waitCtx, cancel := context.WithCancel(context.Background())
		cancelDone := make(chan error, 1)
		go func() {
			_, err := v.getKey(waitCtx, "k1")
			cancelDone <- err
		}()
		cancel()
		if err := <-cancelDone; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter err = %v, want context.Canceled", err)
		}
		close(release)
		if err := <-primaryErr; err != nil {
			t.Fatalf("primary fetch failed after waiter cancel: %v", err)
		}
		if fetchCount.Load() != 1 {
			t.Fatalf("expected 1 coalesced fetch, got %d", fetchCount.Load())
		}

		// Advance to exact cooldown boundary and race unknown-kid lookups.
		clockUnix.Store(start.Add(jwkRefreshCooldown).Unix())
		const goroutines = 16
		var wg sync.WaitGroup
		wg.Add(goroutines)
		for g := 0; g < goroutines; g++ {
			go func(id int) {
				defer wg.Done()
				for i := 0; i < 20; i++ {
					kid := "k2"
					if (id+i)%3 == 0 {
						kid = "missing-kid"
					}
					_, _ = v.getKey(context.Background(), kid)
				}
			}(g)
		}
		wg.Wait()
		if got := fetchCount.Load(); got != 2 {
			t.Fatalf("expected exactly 2 fetches (initial + singleflight rotation), got %d", got)
		}
		if _, err := v.getKey(context.Background(), "k2"); err != nil {
			t.Fatalf("expected rotated key k2 cached, got %v", err)
		}
	})
}

func BenchmarkSessionEdgesR2SignVerifyMaxLen(b *testing.B) {
	base := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("synthetic-bench-session-edges-r2")
	if err != nil {
		b.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }
	expStr := strconv.FormatInt(base.Add(time.Hour).Unix(), 10)
	hostRoom := strings.Repeat("R", maxSessionTokenLen-(2+1+len(expStr)+1+64))
	playerID := strings.Repeat("p", maxSessionTokenLen-(2+4+1+1+len(expStr)+1+64))
	hostTok := s.SignHostWithTTL(hostRoom, time.Hour)
	playerTok := s.SignPlayerWithTTL("ROOM", playerID, time.Hour)

	b.Run("host_exact_512", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if role, _, ok := s.VerifyAt(hostTok, hostRoom, base); !ok || role != RoleHost {
				b.Fatal("expected valid host token")
			}
		}
	})
	b.Run("player_exact_512", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if role, _, ok := s.VerifyAt(playerTok, "ROOM", base); !ok || role != RolePlayer {
				b.Fatal("expected valid player token")
			}
		}
	})
	b.Run("verify_wrong_room", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, ok := s.VerifyAt(playerTok, "NOPE", base); ok {
				b.Fatal("expected reject")
			}
		}
	})
}

func BenchmarkSessionEdgesR2IsTrustedProxyAddr(b *testing.B) {
	cases := []struct {
		name string
		addr string
	}{
		{"loopback_v4", "127.0.0.1:8080"},
		{"cgnat_v4", "100.64.10.20:443"},
		{"ipv4_mapped_v6", "[::ffff:127.0.0.1]:8080"},
		{"public_v4", "198.51.100.42:54321"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = IsTrustedProxyAddr(tc.addr)
			}
		})
	}
}

func BenchmarkIAPEdgesR2ParseAdminEmails(b *testing.B) {
	raw := " Admin1@Example.Test, admin2@example.test , bad user@example.test, ctrl\n@example.test, ADMIN3@EXAMPLE.TEST "
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if len(ParseAdminEmails(raw)) != 3 {
			b.Fatal("unexpected count")
		}
	}
}

func BenchmarkIAPEdgesR2VerifyRequestProxy(b *testing.B) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	priv := edgesR2ES256Key(b)
	kid := "bench-proxy-kid"
	aud := "/projects/1/global/backendServices/1"
	secret := []byte("synthetic-bench-proxy-secret-r2")
	v := edgesR2SeededIAP(priv, kid, aud, []string{"admin@example.test"}, secret, now)
	ctx := context.Background()

	tok := edgesR2SignJWT(b, priv, map[string]any{"alg": "ES256", "kid": kid}, map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   "accounts.google.com:1",
		"email": "admin@example.test",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 600,
	})
	att := SignProxyAssertion(secret, tok, now)

	reqDirect := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqDirect.Header.Set(IAPAssertionHeader, tok)

	reqProxy := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqProxy.Header.Set(ProxyIAPAssertionHeader, tok)
	reqProxy.Header.Set(ProxyAuthHeader, att)

	reqDup := httptest.NewRequest(http.MethodGet, "/admin", nil)
	reqDup.Header.Add(IAPAssertionHeader, tok)
	reqDup.Header.Add(IAPAssertionHeader, tok)

	b.Run("direct_header", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyRequest(ctx, reqDirect); err != nil {
				b.Fatalf("VerifyRequest: %v", err)
			}
		}
	})
	b.Run("proxy_attested", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyRequest(ctx, reqProxy); err != nil {
				b.Fatalf("VerifyRequest: %v", err)
			}
		}
	})
	b.Run("duplicate_header_reject", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyRequest(ctx, reqDup); !errors.Is(err, ErrIAPInvalidToken) {
				b.Fatalf("expected ErrIAPInvalidToken, got %v", err)
			}
		}
	})
}

func BenchmarkIAPEdgesR2VerifyTokenClaims(b *testing.B) {
	now := time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC)
	priv := edgesR2ES256Key(b)
	kid := "bench-claims-kid"
	auds := "/projects/1/global/backendServices/1, /projects/2/global/backendServices/2, /projects/3/global/backendServices/3"
	v := edgesR2SeededIAP(priv, kid, auds, []string{"admin@example.test"}, nil, now)
	ctx := context.Background()
	hdr := map[string]any{"alg": "ES256", "kid": kid}

	validMultiAud := edgesR2SignJWT(b, priv, hdr, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/3/global/backendServices/3",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.test",
		"iat":   now.Unix() - 10,
		"nbf":   now.Unix() - 5,
		"exp":   now.Unix() + 600,
	})
	unauthTok := edgesR2SignJWT(b, priv, hdr, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/global/backendServices/1",
		"sub":   "accounts.google.com:2",
		"email": "user@example.test",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 600,
	})
	nbfFutureTok := edgesR2SignJWT(b, priv, hdr, map[string]any{
		"iss":   iapIssuer,
		"aud":   "/projects/1/global/backendServices/1",
		"sub":   "accounts.google.com:1",
		"email": "admin@example.test",
		"iat":   now.Unix() - 10,
		"nbf":   now.Unix() + 60,
		"exp":   now.Unix() + 600,
	})

	b.Run("valid_multi_aud", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, validMultiAud, now); err != nil {
				b.Fatalf("VerifyToken: %v", err)
			}
		}
	})
	b.Run("unauthorized_email", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, unauthTok, now); !errors.Is(err, ErrIAPUnauthorized) {
				b.Fatalf("expected ErrIAPUnauthorized, got %v", err)
			}
		}
	})
	b.Run("nbf_future_reject", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, nbfFutureTok, now); !errors.Is(err, ErrIAPInvalidToken) {
				b.Fatalf("expected ErrIAPInvalidToken, got %v", err)
			}
		}
	})
}
