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
	"io"
	"math"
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

type hardenR3RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn hardenR3RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func hardenR3JSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func hardenR3JWKSetJSON(t *testing.T, keys map[string]*ecdsa.PublicKey) string {
	t.Helper()
	type jwk struct {
		Kid string `json:"kid"`
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}
	list := make([]jwk, 0, len(keys))
	for kid, pub := range keys {
		list = append(list, jwk{
			Kid: kid,
			Kty: "EC",
			Crv: "P-256",
			Use: "sig",
			Alg: "ES256",
			X:   base64.RawURLEncoding.EncodeToString(pub.X.FillBytes(make([]byte, 32))),
			Y:   base64.RawURLEncoding.EncodeToString(pub.Y.FillBytes(make([]byte, 32))),
		})
	}
	b, err := json.Marshal(map[string]any{"keys": list})
	if err != nil {
		t.Fatalf("marshal jwk set: %v", err)
	}
	return string(b)
}

func hardenR3SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal jwt header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal jwt claims: %v", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	sum := sha256.Sum256([]byte(unsigned))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func hardenR3NewOAuth(t *testing.T, nowFn func() time.Time, rt http.RoundTripper) *GoogleOAuth {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id-r3",
		ClientSecret: "client-secret-r3",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		AuthURL:      "https://auth.example.test/authorize",
		TokenURL:     "https://token.example.test/token",
		UserInfoURL:  "https://userinfo.example.test/me",
		RevokeURL:    "https://revoke.example.test/revoke",
		CookieKey:    key,
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = nowFn
	g.httpClient = &http.Client{Transport: rt}
	return g
}

func TestAuthHardenR3SessionCanonicalEncoding(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	signer, err := NewSigner("r3-test-secret-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return base }

	exp := base.Add(time.Hour).Unix()
	expStr := strconv.FormatInt(exp, 10)
	leadZeroExp := "00" + expStr

	hostPayload := "h|ROOM1|" + expStr
	hostMAC := signer.macHex(hostPayload)
	upperHostMAC := strings.ToUpper(hostMAC)
	mixedHostMACBytes := []byte(hostMAC)
	for i, c := range mixedHostMACBytes {
		if c >= 'a' && c <= 'f' {
			mixedHostMACBytes[i] = c - ('a' - 'A')
			break
		}
	}
	mixedHostMAC := string(mixedHostMACBytes)
	if mixedHostMAC == hostMAC {
		t.Fatal("failed to construct distinct mixed-case hex MAC")
	}

	playerPayload := "p|ROOM1|p-1|" + expStr
	playerMAC := signer.macHex(playerPayload)
	upperPlayerMAC := strings.ToUpper(playerMAC)

	leadHostPayload := "h|ROOM1|" + leadZeroExp
	leadPlayerPayload := "p|ROOM1|p-1|" + leadZeroExp

	cases := []struct {
		name  string
		token string
		room  string
		want  bool
		role  Role
		pid   string
	}{
		{"canonical_host_ok", hostPayload + "|" + hostMAC, "ROOM1", true, RoleHost, ""},
		{"canonical_player_ok", playerPayload + "|" + playerMAC, "room1", true, RolePlayer, "p-1"},
		{"reject_upper_hex_host", hostPayload + "|" + upperHostMAC, "ROOM1", false, "", ""},
		{"reject_upper_hex_player", playerPayload + "|" + upperPlayerMAC, "ROOM1", false, "", ""},
		{"reject_leading_zero_exp_host", leadHostPayload + "|" + signer.macHex(leadHostPayload), "ROOM1", false, "", ""},
		{"reject_leading_zero_exp_player", leadPlayerPayload + "|" + signer.macHex(leadPlayerPayload), "ROOM1", false, "", ""},
		{"reject_short_mac", hostPayload + "|" + hostMAC[:len(hostMAC)-2], "ROOM1", false, "", ""},
		{"reject_long_mac", hostPayload + "|" + hostMAC + "aa", "ROOM1", false, "", ""},
		{"reject_non_hex_mac", hostPayload + "|" + strings.Repeat("z", sha256.Size*2), "ROOM1", false, "", ""},
		{"reject_mixed_case_mac", hostPayload + "|" + mixedHostMAC, "ROOM1", false, "", ""},
	}
	for _, tc := range cases {
		role, pid, ok := signer.VerifyAt(tc.token, tc.room, base)
		if ok != tc.want || role != tc.role || pid != tc.pid {
			t.Errorf("%s: VerifyAt = (%q, %q, %v), want (%q, %q, %v)", tc.name, role, pid, ok, tc.role, tc.pid, tc.want)
		}
	}

	// Rejects non-canonical characters in roomCode and playerID.
	for _, bad := range []string{"", "AB|CD", "AB\x00CD", "AB\tCD", "AB\u00a0CD", "AB\x7fCD"} {
		if tok := signer.SignHostWithTTL(bad, time.Minute); tok != "" {
			t.Errorf("SignHostWithTTL(%q) = %q, want empty", bad, tok)
		}
		if tok := signer.SignPlayerWithTTL("ROOM1", bad, time.Minute); tok != "" {
			t.Errorf("SignPlayerWithTTL(%q) = %q, want empty", bad, tok)
		}
	}
}

func TestAuthHardenR3OAuthReadSessionAndHostSanitization(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	var currentNow atomic.Value
	currentNow.Store(now)

	g := hardenR3NewOAuth(t, func() time.Time { return currentNow.Load().(time.Time) }, hardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unexpected network call")
	}))

	makeReq := func(sess GoogleOAuthSession) *http.Request {
		sealed, err := g.sealJSONWithAAD(sess, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
		return r
	}

	// Unsafe characters in email must be rejected by ReadSession.
	for _, badEmail := range []string{
		"user\r@example.test",
		"user\n@example.test",
		"user\x00@example.test",
		"user\x7f@example.test",
		"user name@example.test",
		"user\t@example.test",
	} {
		req := makeReq(GoogleOAuthSession{Email: badEmail, AccessToken: "valid-tok", ExpiresAt: now.Unix() + 300})
		if _, ok := g.ReadSession(req); ok {
			t.Errorf("ReadSession accepted unsafe email %q", badEmail)
		}
	}

	// Overflow guard when clock is within 30s of math.MaxInt64 must fail closed.
	overflowTime := time.Unix(math.MaxInt64-29, 0).UTC()
	currentNow.Store(overflowTime)
	reqOverflow := makeReq(GoogleOAuthSession{Email: "ok@example.test", AccessToken: "valid-tok", ExpiresAt: math.MaxInt64})
	if _, ok := g.ReadSession(reqOverflow); ok {
		t.Fatal("ReadSession must fail closed when unixNow > math.MaxInt64-30")
	}

	// Exact non-overflow boundary at math.MaxInt64-30: ExpiresAt == math.MaxInt64-1 rejected, math.MaxInt64 accepted.
	boundaryTime := time.Unix(math.MaxInt64-30, 0).UTC()
	currentNow.Store(boundaryTime)
	reqAt := makeReq(GoogleOAuthSession{Email: "ok@example.test", AccessToken: "valid-tok", ExpiresAt: math.MaxInt64})
	if _, ok := g.ReadSession(reqAt); ok {
		t.Fatal("ReadSession must reject ExpiresAt == unixNow+30 at MaxInt64 boundary")
	}

	// sanitizeHostHeader rejects percent-encoding and IPv6 zone IDs.
	for _, badHost := range []string{
		"example.test%2f",
		"example%20.test",
		"[::1%25eth0]",
		"[fe80::1%eth0]:443",
		"a%b.test",
	} {
		if got := sanitizeHostHeader(badHost); got != "" {
			t.Errorf("sanitizeHostHeader(%q) = %q, want empty", badHost, got)
		}
	}
	for _, goodHost := range []string{"quiz.example.test", "quiz.example.test:8443", "[::1]:8080"} {
		if got := sanitizeHostHeader(goodHost); got != goodHost {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", goodHost, got, goodHost)
		}
	}
}

func TestAuthHardenR3OAuthRevokeSurvivesCanceledContext(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	t.Run("direct_revoke_best_effort_with_canceled_ctx", func(t *testing.T) {
		var revokeCalls atomic.Int32
		var gotCtxErr atomic.Bool
		var gotHasDeadline atomic.Bool
		var gotToken atomic.Value

		g := hardenR3NewOAuth(t, func() time.Time { return now }, hardenR3RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			revokeCalls.Add(1)
			gotCtxErr.Store(r.Context().Err() != nil)
			_, hasDL := r.Context().Deadline()
			gotHasDeadline.Store(hasDL)
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			gotToken.Store(vals.Get("token"))
			return hardenR3JSONResp(http.StatusOK, "{}"), nil
		}))

		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		g.revokeTokenBestEffort(canceledCtx, "tok-after-cancel")

		if revokeCalls.Load() != 1 {
			t.Fatalf("revokeCalls = %d, want 1", revokeCalls.Load())
		}
		if gotCtxErr.Load() {
			t.Fatal("revoke request received canceled context; expected context.WithoutCancel")
		}
		if !gotHasDeadline.Load() {
			t.Fatal("revoke request missing timeout deadline")
		}
		if gotToken.Load() != "tok-after-cancel" {
			t.Fatalf("revoked token = %v, want tok-after-cancel", gotToken.Load())
		}
	})

	t.Run("handle_disconnect_revokes_even_when_request_canceled", func(t *testing.T) {
		var revoked atomic.Int32
		g := hardenR3NewOAuth(t, func() time.Time { return now }, hardenR3RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host == "revoke.example.test" {
				revoked.Add(1)
				if r.Context().Err() != nil {
					return nil, r.Context().Err()
				}
				return hardenR3JSONResp(http.StatusOK, "{}"), nil
			}
			return hardenR3JSONResp(http.StatusNotFound, "{}"), nil
		}))

		sealed, err := g.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "host@example.test",
			AccessToken: "disconnect-tok",
			ExpiresAt:   now.Add(time.Hour).Unix(),
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil).WithContext(canceledCtx)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
		rec := httptest.NewRecorder()
		g.HandleDisconnect().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("HandleDisconnect status = %d, want 200", rec.Code)
		}
		if revoked.Load() != 1 {
			t.Fatalf("revoked = %d, want 1", revoked.Load())
		}
		cleared := false
		for _, c := range rec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName && c.MaxAge == -1 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("HandleDisconnect did not clear OAuth cookie")
		}
	})

	t.Run("handle_callback_revokes_on_userinfo_failure_with_canceled_ctx", func(t *testing.T) {
		var revoked atomic.Int32
		canceledCtx, cancel := context.WithCancel(context.Background())

		g := hardenR3NewOAuth(t, func() time.Time { return now }, hardenR3RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "token.example.test":
				return hardenR3JSONResp(http.StatusOK, `{"access_token":"live-tok","expires_in":3600,"token_type":"Bearer"}`), nil
			case "userinfo.example.test":
				cancel()
				return hardenR3JSONResp(http.StatusInternalServerError, `{}`), nil
			case "revoke.example.test":
				revoked.Add(1)
				if r.Context().Err() != nil {
					return nil, r.Context().Err()
				}
				return hardenR3JSONResp(http.StatusOK, `{}`), nil
			default:
				return nil, errors.New("unexpected host")
			}
		}))

		sealedState, err := g.sealJSONWithAAD(oauthStatePayload{
			State:        "state-1",
			CodeVerifier: "verifier-1",
			ReturnTo:     "/host",
			ExpiresAt:    now.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("sealJSONWithAAD state: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=state-1&code=code-1", nil).WithContext(canceledCtx)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
		rec := httptest.NewRecorder()
		g.HandleCallback(nil).ServeHTTP(rec, req)

		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/host?oauth_error=userinfo_failed" {
			t.Fatalf("callback redirect = (%d, %q), want (302, /host?oauth_error=userinfo_failed)", rec.Code, rec.Header().Get("Location"))
		}
		if revoked.Load() != 1 {
			t.Fatalf("expected revocation on canceled callback failure, got %d", revoked.Load())
		}
	})
}

func TestAuthHardenR3IAPConfigProxyAndClockHardening(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)

	// NewIAPVerifier defaults whitespace-only JWKURL and strips unsafe admin emails.
	vCfg := NewIAPVerifier(IAPConfig{
		Required: true,
		Audience: "/projects/1/apps/quiz",
		JWKURL:   "   \t\n  ",
		AdminEmails: map[string]struct{}{
			"  ADMIN@Example.Test ":   {},
			"bad\remail@example.test": {},
			"bad email@example.test":  {},
			"ctrl\x00@example.test":   {},
			"":                        {},
		},
	})
	if vCfg.cfg.JWKURL != DefaultIAPJWKURL {
		t.Fatalf("JWKURL = %q, want %q", vCfg.cfg.JWKURL, DefaultIAPJWKURL)
	}
	if !vCfg.IsAllowedEmail("admin@example.test") {
		t.Fatal("expected normalized admin email to be allowed")
	}
	if len(vCfg.cfg.AdminEmails) != 1 {
		t.Fatalf("AdminEmails len = %d, want 1 (%v)", len(vCfg.cfg.AdminEmails), vCfg.cfg.AdminEmails)
	}

	// SignProxyAssertion rejects unsafe control runes in JWT.
	secret := bytes.Repeat([]byte{0x42}, 32)
	for _, badJWT := range []string{"a.b.c\x00", "a.b.c\x1f", "a.b.c\x7f", "a.b c"} {
		if sig := SignProxyAssertion(secret, badJWT, base); sig != "" {
			t.Errorf("SignProxyAssertion(%q) = %q, want empty", badJWT, sig)
		}
	}

	// verifyProxyAssertionWithKey rejects negative unixNow where ts - unixNow would overflow int64.
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	overflowTS := strconv.FormatInt(math.MaxInt64-10, 10)
	overflowAuth := overflowTS + "." + strings.Repeat("a", sha256.Size*2)
	if verifyProxyAssertionWithKey(proxyKey, "hdr.pay.sig", overflowAuth, time.Unix(-100, 0).UTC()) {
		t.Fatal("verifyProxyAssertionWithKey must reject negative unixNow (overflow guard)")
	}
	if verifyProxyAssertionWithKey(proxyKey, "hdr.pay.sig", overflowAuth, time.Unix(0, 0).UTC()) {
		t.Fatal("verifyProxyAssertionWithKey must reject unixNow == 0")
	}

	// Backward clock jump must invalidate cache freshness and cooldown, and nil ctx must not panic.
	k1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey k1: %v", err)
	}
	k2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey k2: %v", err)
	}

	var clock atomic.Int64
	clock.Store(base.UnixNano())
	var fetches atomic.Int32

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwks.example.test/keys",
	})
	v.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	v.httpClient = &http.Client{
		Transport: hardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
			n := fetches.Add(1)
			if n == 1 {
				return hardenR3JSONResp(http.StatusOK, hardenR3JWKSetJSON(t, map[string]*ecdsa.PublicKey{"kid-1": &k1.PublicKey})), nil
			}
			return hardenR3JSONResp(http.StatusOK, hardenR3JWKSetJSON(t, map[string]*ecdsa.PublicKey{
				"kid-1": &k1.PublicKey,
				"kid-2": &k2.PublicKey,
			})), nil
		}),
	}

	// Nil context in refreshKeys must not panic and completes initial fetch (#1).
	//nolint:staticcheck // intentionally testing nil context hardening.
	if err := v.refreshKeys(nil); err != nil {
		t.Fatalf("refreshKeys(nil) failed: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("fetches = %d, want 1", fetches.Load())
	}

	// Move clock slightly backwards (jitter): cooldown and cache freshness must remain active
	// so concurrent clock skew cannot trigger spurious JWK refetch storms.
	earlier := base.Add(-10 * time.Second)
	clock.Store(earlier.UnixNano())
	tok2 := hardenR3SignJWT(t, k2,
		map[string]any{"alg": "ES256", "kid": "kid-2"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/1/apps/quiz",
			"email": "admin@example.test",
			"iat":   earlier.Unix(),
			"exp":   earlier.Add(time.Minute).Unix(),
		},
	)
	if _, err := v.VerifyToken(context.Background(), tok2, earlier); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("VerifyToken(kid-2) during cooldown jitter = %v, want ErrIAPUnknownKey", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected cooldown to remain active under backward clock jitter: fetches=%d, want 1", fetches.Load())
	}

	// Known kid-1 stays warm during backward clock jitter (no refetch).
	tok1 := hardenR3SignJWT(t, k1,
		map[string]any{"alg": "ES256", "kid": "kid-1"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/1/apps/quiz",
			"email": "admin@example.test",
			"iat":   earlier.Unix(),
			"exp":   earlier.Add(time.Minute).Unix(),
		},
	)
	if _, err := v.VerifyToken(context.Background(), tok1, earlier); err != nil {
		t.Fatalf("VerifyToken(kid-1) during backward clock jitter failed: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected warm cache to avoid refetch under backward clock jitter: fetches=%d, want 1", fetches.Load())
	}

	// Once clock advances to cooldown boundary, unknown kid-2 refreshes cleanly (#2).
	atCooldown := base.Add(jwkRefreshCooldown)
	clock.Store(atCooldown.UnixNano())
	tok2After := hardenR3SignJWT(t, k2,
		map[string]any{"alg": "ES256", "kid": "kid-2"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/1/apps/quiz",
			"email": "admin@example.test",
			"iat":   atCooldown.Unix(),
			"exp":   atCooldown.Add(time.Minute).Unix(),
		},
	)
	if ident, err := v.VerifyToken(context.Background(), tok2After, atCooldown); err != nil || !ident.IsAdmin {
		t.Fatalf("VerifyToken(kid-2) after cooldown = (%+v, %v), want admin success", ident, err)
	}
	if fetches.Load() != 2 {
		t.Fatalf("expected refresh after cooldown: fetches=%d, want 2", fetches.Load())
	}
}

func TestAuthHardenR3ConcurrentCancelAndBoundsRace(t *testing.T) {
	base := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	signer, err := NewSigner("r3-race-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return base }
	hostTok := signer.SignHost("RACE1")

	var clock atomic.Int64
	clock.Store(base.UnixNano())

	g := hardenR3NewOAuth(t, func() time.Time { return time.Unix(0, clock.Load()).UTC() }, hardenR3RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Context().Err() != nil {
			return nil, r.Context().Err()
		}
		return hardenR3JSONResp(http.StatusOK, "{}"), nil
	}))
	sealedValid, err := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "tok-race",
		ExpiresAt:   base.Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwksBody := hardenR3JWKSetJSON(t, map[string]*ecdsa.PublicKey{"k1": &k.PublicKey})
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/quiz",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwks.example.test/keys",
	})
	v.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	v.httpClient = &http.Client{
		Transport: hardenR3RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return hardenR3JSONResp(http.StatusOK, jwksBody), nil
		}),
	}
	validJWT := hardenR3SignJWT(t, k,
		map[string]any{"alg": "ES256", "kid": "k1"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/1/apps/quiz",
			"email": "admin@example.test",
			"iat":   base.Unix(),
			"exp":   base.Add(time.Hour).Unix(),
		},
	)
	proxySecret := bytes.Repeat([]byte{0x7a}, 32)
	v.proxyKey = DeriveSubkey(proxySecret, subkeyLabelProxyHMAC)
	proxySig := SignProxyAssertion(proxySecret, validJWT, base)

	const workers = 12
	start := make(chan struct{})
	errCh := make(chan error, workers*4)
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for j := 0; j < 25; j++ {
				if j%3 == 0 {
					clock.Store(base.Add(time.Duration(id-j) * time.Second).UnixNano())
				}
				if _, _, ok := signer.VerifyAt(hostTok, "race1", base); !ok {
					errCh <- errors.New("expected valid host token")
					return
				}
				readReq := httptest.NewRequest(http.MethodGet, "/", nil)
				readReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedValid})
				if _, ok := g.ReadSession(readReq); !ok {
					errCh <- errors.New("expected valid oauth session")
					return
				}
				ctx, cancel := context.WithCancel(context.Background())
				if (id+j)%2 == 0 {
					cancel()
				}
				discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil).WithContext(ctx)
				discReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedValid})
				discRec := httptest.NewRecorder()
				g.HandleDisconnect().ServeHTTP(discRec, discReq)
				cancel()
				if discRec.Code != http.StatusOK {
					errCh <- errors.New("expected 200 from HandleDisconnect")
					return
				}

				iapReq := httptest.NewRequest(http.MethodGet, "/host", nil)
				iapReq.Header.Set(ProxyIAPAssertionHeader, validJWT)
				iapReq.Header.Set(ProxyAuthHeader, proxySig)
				if _, err := v.VerifyRequest(context.Background(), iapReq); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent race check failed: %v", err)
	}
}
