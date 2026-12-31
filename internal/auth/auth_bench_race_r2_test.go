package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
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

func r2MustES256Key(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	return priv
}

func r2SignES256JWT(tb testing.TB, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	tb.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		tb.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		tb.Fatalf("marshal claims: %v", err)
	}
	hEnc := base64.RawURLEncoding.EncodeToString(hb)
	cEnc := base64.RawURLEncoding.EncodeToString(cb)
	signingInput := hEnc + "." + cEnc
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		tb.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r2MakeIDToken(tb testing.TB, nonce string) string {
	tb.Helper()
	hb := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]any{"nonce": nonce})
	if err != nil {
		tb.Fatalf("marshal id_token claims: %v", err)
	}
	pb := base64.RawURLEncoding.EncodeToString(payload)
	return hb + "." + pb + ".c2ln"
}

func r2NewSeededIAPVerifier(priv *ecdsa.PrivateKey, kid, audience string, admins []string, proxySecret []byte, now time.Time) *IAPVerifier {
	adminSet := make(map[string]struct{}, len(admins))
	for _, a := range admins {
		adminSet[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
	}
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          audience,
		AdminEmails:       adminSet,
		JWKURL:            "http://127.0.0.1:0/unused",
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return now }
	v.mu.Lock()
	v.keys[kid] = &priv.PublicKey
	v.fetchedAt = now
	v.mu.Unlock()
	return v
}

func r2NewTestOAuth(t *testing.T, now time.Time, tokenURL, userInfoURL, revokeURL string) *GoogleOAuth {
	t.Helper()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "test-client-id",
		ClientSecret: "test-client-secret",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		AuthURL:      "https://auth.example.test/o/oauth2/v2/auth",
		TokenURL:     tokenURL,
		UserInfoURL:  userInfoURL,
		RevokeURL:    revokeURL,
		CookieKey:    []byte("synthetic-r2-cookie-master-key-01"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	return g
}

func TestSessionR2ErrorPathsAndSkewBoundaries(t *testing.T) {
	base := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("synthetic-r2-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	// DeriveSubkey determinism and domain separation with edge inputs.
	k1 := DeriveSubkey(nil, "")
	k2 := DeriveSubkey(nil, "")
	if len(k1) != sha256.Size || string(k1) != string(k2) {
		t.Fatalf("expected deterministic 32-byte subkey for empty master/label, got len=%d", len(k1))
	}
	kA := DeriveSubkey([]byte("master"), "label-a")
	kB := DeriveSubkey([]byte("master"), "label-b")
	if string(kA) == string(kB) {
		t.Fatal("expected distinct subkeys for distinct labels")
	}

	// Exact expiry boundary: exp == unixNow rejected; exp == unixNow+1 accepted.
	hostTok := s.SignHostWithTTL("ab12", 10*time.Second)
	if hostTok == "" {
		t.Fatal("expected non-empty host token")
	}
	expTime := base.Add(10 * time.Second)
	if role, _, ok := s.VerifyAt(hostTok, "AB12", expTime); ok || role != "" {
		t.Fatalf("expected host token rejected at exact exp boundary, got role=%q ok=%v", role, ok)
	}
	if role, pid, ok := s.VerifyAt(hostTok, " ab12 ", expTime.Add(-time.Second)); !ok || role != RoleHost || pid != "" {
		t.Fatalf("expected host token accepted 1s before exp, got role=%q pid=%q ok=%v", role, pid, ok)
	}

	playerTok := s.SignPlayerWithTTL("ab12", "player_01", 10*time.Second)
	if playerTok == "" {
		t.Fatal("expected non-empty player token")
	}
	if _, _, ok := s.VerifyAt(playerTok, "AB12", expTime); ok {
		t.Fatal("expected player token rejected at exact exp boundary")
	}
	if role, pid, ok := s.VerifyAt("  "+playerTok+"\n", "ab12", expTime.Add(-time.Second)); !ok || role != RolePlayer || pid != "player_01" {
		t.Fatalf("expected player token accepted 1s before exp with outer whitespace trimmed, got role=%q pid=%q ok=%v", role, pid, ok)
	}

	// Malformed tokens: overflow exp, non-ASCII digits, extra delimiters, unknown role, bad MAC lengths.
	malformed := []struct {
		name  string
		token string
		room  string
	}{
		{"empty_token", "", "AB12"},
		{"empty_room", hostTok, ""},
		{"oversized_room", hostTok, strings.Repeat("A", maxSessionTokenLen+1)},
		{"room_with_pipe", hostTok, "AB|12"},
		{"room_with_newline", hostTok, "AB\n12"},
		{"unknown_role_upper", "H|AB12|" + strconv.FormatInt(expTime.Unix(), 10) + "|00", "AB12"},
		{"unknown_role_other", "a|AB12|" + strconv.FormatInt(expTime.Unix(), 10) + "|00", "AB12"},
		{"host_extra_segment", hostTok + "|extra", "AB12"},
		{"player_extra_segment", playerTok + "|extra", "AB12"},
		{"host_missing_mac", "h|AB12|" + strconv.FormatInt(expTime.Unix(), 10), "AB12"},
		{"player_missing_mac", "p|AB12|p1|" + strconv.FormatInt(expTime.Unix(), 10), "AB12"},
		{"host_overflow_exp", "h|AB12|99999999999999999999999999|" + strings.Repeat("a", 64), "AB12"},
		{"player_overflow_exp", "p|AB12|p1|99999999999999999999999999|" + strings.Repeat("a", 64), "AB12"},
		{"host_arabic_digits_exp", "h|AB12|١٢٣٤٥|" + strings.Repeat("a", 64), "AB12"},
		{"host_plus_exp", "h|AB12|+9999999999|" + strings.Repeat("a", 64), "AB12"},
		{"host_lowercase_room_in_token", "h|ab12|" + strconv.FormatInt(expTime.Unix(), 10) + "|" + s.macHex("h|ab12|"+strconv.FormatInt(expTime.Unix(), 10)), "AB12"},
		{"host_short_mac", "h|AB12|" + strconv.FormatInt(expTime.Unix(), 10) + "|abcd", "AB12"},
		{"host_nonhex_mac", "h|AB12|" + strconv.FormatInt(expTime.Unix(), 10) + "|" + strings.Repeat("z", 64), "AB12"},
		{"player_wrong_room", playerTok, "ZZZZ"},
		{"player_control_char_id", "p|AB12|p\t1|" + strconv.FormatInt(expTime.Unix(), 10) + "|" + s.macHex("p|AB12|p\t1|"+strconv.FormatInt(expTime.Unix(), 10)), "AB12"},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			if role, pid, ok := s.VerifyAt(tc.token, tc.room, base); ok || role != "" || pid != "" {
				t.Fatalf("expected reject, got role=%q pid=%q ok=%v", role, pid, ok)
			}
		})
	}

	// Nil now function on Signer falls back to time.Now safely.
	sNilNow := &Signer{secret: s.secret, sessionKey: s.sessionKey, ttl: 0, now: nil}
	liveTok := sNilNow.SignHost("LIVE")
	if liveTok == "" {
		t.Fatal("expected SignHost with nil now and zero ttl to succeed")
	}
	if role, _, ok := sNilNow.Verify(liveTok, "LIVE"); !ok || role != RoleHost {
		t.Fatalf("expected Verify with nil now to succeed, got role=%q ok=%v", role, ok)
	}
	livePlayer := sNilNow.SignPlayerWithTTL("LIVE", "p99", -5*time.Second)
	if role, pid, ok := sNilNow.Verify(livePlayer, "LIVE"); !ok || role != RolePlayer || pid != "p99" {
		t.Fatalf("expected negative TTL to default cleanly, got role=%q pid=%q ok=%v", role, pid, ok)
	}

	// Trusted proxy and IsHTTPS boundary matrix.
	proxyCases := []struct {
		addr string
		want bool
	}{
		{"", false},
		{"not-an-ip", false},
		{"127.0.0.1:8080", true},
		{"[::1]:8443", true},
		{"10.0.0.1", true},
		{"172.16.0.5:443", true},
		{"192.168.1.2:1234", true},
		{"169.254.169.254:80", true},
		{"fe80::1", true},
		{"fd00::42", true},
		{"100.63.255.255", false},
		{"100.64.0.0", true},
		{"100.127.255.255", true},
		{"100.128.0.0", false},
		{"::ffff:127.0.0.1", true},
		{"::ffff:100.64.1.1", true},
		{"::ffff:8.8.8.8", false},
		{"8.8.8.8:443", false},
	}
	for _, tc := range proxyCases {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}

	if IsHTTPS(nil) {
		t.Fatal("expected IsHTTPS(nil) == false")
	}
	reqTLS := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	reqTLS.RemoteAddr = "203.0.113.10:443"
	reqTLS.TLS = &tls.ConnectionState{}
	if !IsHTTPS(reqTLS) {
		t.Fatal("expected direct TLS request to report HTTPS even from public IP")
	}
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.10:12345"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(reqUntrusted) {
		t.Fatal("expected untrusted proxy X-Forwarded-Proto to be ignored")
	}
	reqChainHTTPS := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	reqChainHTTPS.RemoteAddr = "100.64.0.9:8080"
	reqChainHTTPS.Header.Set("X-Forwarded-Proto", " HTTPS , http ")
	if !IsHTTPS(reqChainHTTPS) {
		t.Fatal("expected first X-Forwarded-Proto hop https from CGNAT proxy to report true")
	}
	reqChainHTTP := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	reqChainHTTP.RemoteAddr = "100.64.0.9:8080"
	reqChainHTTP.Header.Set("X-Forwarded-Proto", "http, https")
	if IsHTTPS(reqChainHTTP) {
		t.Fatal("expected first X-Forwarded-Proto hop http to report false")
	}
}

func TestIAPR2ErrorPathsOverflowSkewAndSingleflightCancelRace(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	priv := r2MustES256Key(t)
	kid := "kid-r2-1"
	aud := "/projects/12345/global/backendServices/1, /projects/12345/global/backendServices/2"
	proxySecret := []byte("synthetic-r2-proxy-secret")

	// Overflow-safe skew helpers.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64, 30) {
		t.Fatal("isExpiredWithSkew must not underflow at MinInt64")
	}
	if !isExpiredWithSkew(100, 130, 30) || isExpiredWithSkew(101, 130, 30) {
		t.Fatal("isExpiredWithSkew exact boundary mismatch")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64, 30) {
		t.Fatal("isFutureWithSkew must not overflow at MaxInt64")
	}
	if !isFutureWithSkew(131, 100, 30) || isFutureWithSkew(130, 100, 30) {
		t.Fatal("isFutureWithSkew exact boundary mismatch")
	}

	// ParseAdminEmails filtering.
	emails := ParseAdminEmails(" Admin@Example.Test , , bad user@example.test, ctrl\n@example.test, second@example.test ")
	if len(emails) != 2 {
		t.Fatalf("expected 2 valid admin emails, got %v", emails)
	}
	if _, ok := emails["admin@example.test"]; !ok {
		t.Fatal("expected admin@example.test present")
	}
	if _, ok := emails["second@example.test"]; !ok {
		t.Fatal("expected second@example.test present")
	}

	// Proxy assertion error paths and exact +-60s boundaries.
	sampleJWT := "hdr.pay.sig"
	if got := SignProxyAssertion(nil, sampleJWT, now); got != "" {
		t.Fatalf("expected empty sig for nil secret, got %q", got)
	}
	if got := SignProxyAssertion(proxySecret, "bad jwt", now); got != "" {
		t.Fatalf("expected empty sig for whitespace JWT, got %q", got)
	}
	if got := SignProxyAssertion(proxySecret, sampleJWT, time.Unix(0, 0).UTC()); got != "" {
		t.Fatalf("expected empty sig at epoch 0, got %q", got)
	}
	if got := SignProxyAssertion(proxySecret, strings.Repeat("a", maxIAPTokenLen+1), now); got != "" {
		t.Fatalf("expected empty sig for oversized JWT, got %q", got)
	}

	authNow := SignProxyAssertion(proxySecret, sampleJWT, now)
	if !VerifyProxyAssertion(proxySecret, sampleJWT, authNow, now.Add(60*time.Second)) {
		t.Fatal("expected proxy assertion valid at +60s boundary")
	}
	if VerifyProxyAssertion(proxySecret, sampleJWT, authNow, now.Add(61*time.Second)) {
		t.Fatal("expected proxy assertion rejected at +61s")
	}
	if !VerifyProxyAssertion(proxySecret, sampleJWT, authNow, now.Add(-60*time.Second)) {
		t.Fatal("expected proxy assertion valid at -60s boundary")
	}
	if VerifyProxyAssertion(proxySecret, sampleJWT, authNow, now.Add(-61*time.Second)) {
		t.Fatal("expected proxy assertion rejected at -61s")
	}
	dot := strings.IndexByte(authNow, '.')
	upperMAC := authNow[:dot+1] + strings.ToUpper(authNow[dot+1:])
	leadingZeroTS := "0" + authNow
	plusTS := "+" + authNow
	for _, tc := range []struct {
		name string
		jwt  string
		auth string
	}{
		{"uppercase_hex_mac", sampleJWT, upperMAC},
		{"leading_zero_ts", sampleJWT, leadingZeroTS},
		{"plus_ts", sampleJWT, plusTS},
		{"short_mac", sampleJWT, authNow[:len(authNow)-2]},
		{"extra_dot", sampleJWT, authNow + ".extra"},
		{"missing_dot", sampleJWT, "123456789"},
		{"tampered_jwt", "hdr.pay2.sig", authNow},
		{"empty_auth", sampleJWT, ""},
		{"oversized_auth", sampleJWT, strings.Repeat("1", maxProxyAuthLen+1)},
	} {
		t.Run("proxy_"+tc.name, func(t *testing.T) {
			if VerifyProxyAssertion(proxySecret, tc.jwt, tc.auth, now) {
				t.Fatalf("expected VerifyProxyAssertion false for %s", tc.name)
			}
		})
	}
	if verifyProxyAssertionWithKey(nil, sampleJWT, authNow, now) {
		t.Fatal("expected verifyProxyAssertionWithKey false for empty key")
	}

	v := r2NewSeededIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, proxySecret, now)
	ctx := context.Background()
	goodClaims := func(mutate func(map[string]any)) map[string]any {
		c := map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/12345/global/backendServices/2",
			"sub":   "accounts.google.com:12345",
			"email": " Admin@Example.Test ",
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 300,
		}
		if mutate != nil {
			mutate(c)
		}
		return c
	}
	goodHdr := map[string]any{"alg": "ES256", "kid": kid}

	// Valid token against 2nd audience entry succeeds.
	validTok := r2SignES256JWT(t, priv, goodHdr, goodClaims(nil))
	ident, err := v.VerifyToken(ctx, validTok, now)
	if err != nil || !ident.IsAdmin || ident.Email != "admin@example.test" {
		t.Fatalf("expected valid identity, got ident=%+v err=%v", ident, err)
	}

	// Non-allowlisted user returns ErrIAPUnauthorized with IsAdmin=false.
	otherTok := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["email"] = "guest@example.test"
	}))
	otherIdent, err := v.VerifyToken(ctx, otherTok, now)
	if !errors.Is(err, ErrIAPUnauthorized) || otherIdent == nil || otherIdent.IsAdmin || otherIdent.Email != "guest@example.test" {
		t.Fatalf("expected ErrIAPUnauthorized with non-admin identity, got ident=%+v err=%v", otherIdent, err)
	}

	// Exact JWT skew boundaries.
	expAtNeg30 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["iat"] = now.Unix() - 100
		c["exp"] = now.Unix() - 30
	}))
	if _, err := v.VerifyToken(ctx, expAtNeg30, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected exp == now-30 rejected, got %v", err)
	}
	expAtNeg29 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["iat"] = now.Unix() - 100
		c["exp"] = now.Unix() - 29
	}))
	if _, err := v.VerifyToken(ctx, expAtNeg29, now); err != nil {
		t.Fatalf("expected exp == now-29 accepted, got %v", err)
	}
	iatAtPlus30 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["iat"] = now.Unix() + 30
		c["exp"] = now.Unix() + 60
	}))
	if _, err := v.VerifyToken(ctx, iatAtPlus30, now); err != nil {
		t.Fatalf("expected iat == now+30 accepted, got %v", err)
	}
	iatAtPlus31 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["iat"] = now.Unix() + 31
		c["exp"] = now.Unix() + 60
	}))
	if _, err := v.VerifyToken(ctx, iatAtPlus31, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected iat == now+31 rejected, got %v", err)
	}
	nbfAtPlus30 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["nbf"] = now.Unix() + 30
	}))
	if _, err := v.VerifyToken(ctx, nbfAtPlus30, now); err != nil {
		t.Fatalf("expected nbf == now+30 accepted, got %v", err)
	}
	nbfAtPlus31 := r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) {
		c["nbf"] = now.Unix() + 31
	}))
	if _, err := v.VerifyToken(ctx, nbfAtPlus31, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected nbf == now+31 rejected, got %v", err)
	}

	// Malformed JWT matrix.
	parts := strings.Split(validTok, ".")
	badSigBytes, _ := base64.RawURLEncoding.DecodeString(parts[2])
	badSigBytes[0] ^= 0x01
	flippedSig := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(badSigBytes)
	shortSig := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(badSigBytes[:63])
	badPayloadJSON := r2SignRawPayloadJWT(t, priv, goodHdr, "{not-json")

	tokenCases := []struct {
		name    string
		tok     string
		wantErr error
	}{
		{"empty", "", ErrIAPInvalidToken},
		{"two_parts", "a.b", ErrIAPInvalidToken},
		{"four_parts", "a.b.c.d", ErrIAPInvalidToken},
		{"oversized", strings.Repeat("a", maxIAPTokenLen+1), ErrIAPInvalidToken},
		{"whitespace_inside", parts[0] + "." + parts[1] + " ." + parts[2], ErrIAPInvalidToken},
		{"control_char", parts[0] + ".\x01." + parts[2], ErrIAPInvalidToken},
		{"bad_header_b64", "!!!.b.c", ErrIAPInvalidToken},
		{"bad_header_json", base64.RawURLEncoding.EncodeToString([]byte("{")) + ".b.c", ErrIAPInvalidToken},
		{"wrong_alg", r2SignES256JWT(t, priv, map[string]any{"alg": "RS256", "kid": kid}, goodClaims(nil)), ErrIAPInvalidToken},
		{"missing_kid", r2SignES256JWT(t, priv, map[string]any{"alg": "ES256"}, goodClaims(nil)), ErrIAPInvalidToken},
		{"oversized_kid", r2SignES256JWT(t, priv, map[string]any{"alg": "ES256", "kid": strings.Repeat("k", maxIAPKidLen+1)}, goodClaims(nil)), ErrIAPInvalidToken},
		{"crit_present", r2SignES256JWT(t, priv, map[string]any{"alg": "ES256", "kid": kid, "crit": []string{"exp"}}, goodClaims(nil)), ErrIAPInvalidToken},
		{"flipped_sig", flippedSig, ErrIAPInvalidToken},
		{"short_sig", shortSig, ErrIAPInvalidToken},
		{"bad_payload_json", badPayloadJSON, ErrIAPInvalidToken},
		{"wrong_issuer", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["iss"] = "https://evil.example.test" })), ErrIAPInvalidToken},
		{"wrong_audience", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["aud"] = "/projects/other" })), ErrIAPInvalidAudience},
		{"exp_le_iat", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["exp"] = c["iat"] })), ErrIAPInvalidToken},
		{"negative_nbf", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["nbf"] = -1 })), ErrIAPInvalidToken},
		{"nbf_eq_exp", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["nbf"] = c["exp"] })), ErrIAPInvalidToken},
		{"unsafe_email_ctrl", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["email"] = "admin@example.test\x00" })), ErrIAPInvalidToken},
		{"unsafe_sub_ctrl", r2SignES256JWT(t, priv, goodHdr, goodClaims(func(c map[string]any) { c["sub"] = "sub\r\n" })), ErrIAPInvalidToken},
	}
	for _, tc := range tokenCases {
		t.Run("jwt_"+tc.name, func(t *testing.T) {
			if _, err := v.VerifyToken(ctx, tc.tok, now); !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyToken(%s) err = %v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}

	// VerifyRequest edge cases.
	if _, err := v.VerifyRequest(ctx, nil); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader for nil request, got %v", err)
	}
	reqOnlyOneProxy := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOnlyOneProxy.Header.Set(ProxyIAPAssertionHeader, validTok)
	if _, err := v.VerifyRequest(ctx, reqOnlyOneProxy); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("expected ErrIAPMissingHeader when proxy auth missing, got %v", err)
	}
	reqBadProxyAuth := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBadProxyAuth.Header.Set(ProxyIAPAssertionHeader, validTok)
	reqBadProxyAuth.Header.Set(ProxyAuthHeader, authNow) // bound to sampleJWT, not validTok
	if _, err := v.VerifyRequest(ctx, reqBadProxyAuth); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("expected ErrIAPInvalidProxyAuth, got %v", err)
	}
	reqBlankAndValid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqBlankAndValid.Header.Add(IAPAssertionHeader, "   ")
	reqBlankAndValid.Header.Add(IAPAssertionHeader, validTok)
	if ident, err := v.VerifyRequest(ctx, reqBlankAndValid); err != nil || !ident.IsAdmin {
		t.Fatalf("expected blank duplicate header to be skipped, got ident=%+v err=%v", ident, err)
	}
	reqDup := httptest.NewRequest(http.MethodGet, "/", nil)
	reqDup.Header.Add(IAPAssertionHeader, validTok)
	reqDup.Header.Add(IAPAssertionHeader, validTok)
	if _, err := v.VerifyRequest(ctx, reqDup); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected duplicate non-empty IAP header rejected, got %v", err)
	}

	// Singleflight cancellation: a canceled waiter gets ctx.Err() while the underlying fetch completes for others.
	fetchStarted := make(chan struct{})
	releaseFetch := make(chan struct{})
	var fetchCount atomic.Int32
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		if fetchCount.Load() == 1 {
			close(fetchStarted)
			<-releaseFetch
		}
		x := base64.RawURLEncoding.EncodeToString(priv.PublicKey.X.FillBytes(make([]byte, 32)))
		y := base64.RawURLEncoding.EncodeToString(priv.PublicKey.Y.FillBytes(make([]byte, 32)))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"kid": kid, "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x, "y": y},
			},
		})
	}))
	defer jwkSrv.Close()

	sfv := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    aud,
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      jwkSrv.URL,
	})
	sfv.now = func() time.Time { return now }

	var wg sync.WaitGroup
	var leaderErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, leaderErr = sfv.VerifyToken(context.Background(), validTok, now)
	}()
	<-fetchStarted

	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelErrCh := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := sfv.VerifyToken(cancelCtx, validTok, now)
		cancelErrCh <- err
	}()
	cancel()
	if err := <-cancelErrCh; !errors.Is(err, context.Canceled) {
		close(releaseFetch)
		wg.Wait()
		t.Fatalf("expected canceled waiter to get context.Canceled, got %v", err)
	}
	close(releaseFetch)
	wg.Wait()
	if leaderErr != nil {
		t.Fatalf("expected leader fetch to succeed despite canceled waiter, got %v", leaderErr)
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("expected single JWK fetch, got %d", fetchCount.Load())
	}

	// Stale cached key fallback on transient JWK fetch failure.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer failSrv.Close()
	staleV := r2NewSeededIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, nil, now)
	staleV.cfg.JWKURL = failSrv.URL
	staleV.mu.Lock()
	staleV.fetchedAt = now.Add(-2 * jwkCacheTTL)
	staleV.mu.Unlock()
	if ident, err := staleV.VerifyToken(ctx, validTok, now); err != nil || !ident.IsAdmin {
		t.Fatalf("expected stale cached key fallback on transient 502, got ident=%+v err=%v", ident, err)
	}

	// Concurrent verification race across valid, proxy-attested, unauthorized, and malformed inputs.
	validProxyAuth := SignProxyAssertion(proxySecret, validTok, now)
	var rwg sync.WaitGroup
	for gIdx := 0; gIdx < 12; gIdx++ {
		rwg.Add(1)
		go func(id int) {
			defer rwg.Done()
			for i := 0; i < 40; i++ {
				switch (id + i) % 4 {
				case 0:
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set(IAPAssertionHeader, validTok)
					if _, err := v.VerifyRequest(ctx, req); err != nil {
						t.Errorf("valid VerifyRequest failed: %v", err)
					}
				case 1:
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set(ProxyIAPAssertionHeader, validTok)
					req.Header.Set(ProxyAuthHeader, validProxyAuth)
					if _, err := v.VerifyRequest(ctx, req); err != nil {
						t.Errorf("proxy VerifyRequest failed: %v", err)
					}
				case 2:
					if _, err := v.VerifyToken(ctx, otherTok, now); !errors.Is(err, ErrIAPUnauthorized) {
						t.Errorf("expected ErrIAPUnauthorized, got %v", err)
					}
				case 3:
					if _, err := v.VerifyToken(ctx, flippedSig, now); !errors.Is(err, ErrIAPInvalidToken) {
						t.Errorf("expected ErrIAPInvalidToken, got %v", err)
					}
				}
			}
		}(gIdx)
	}
	rwg.Wait()
}

func r2SignRawPayloadJWT(tb testing.TB, priv *ecdsa.PrivateKey, header map[string]any, rawPayload string) string {
	tb.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		tb.Fatalf("marshal header: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString([]byte(rawPayload))
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		tb.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestGoogleOAuthR2ErrorPathsNonceSkewAndConcurrentRace(t *testing.T) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)

	var revokeCalls atomic.Int32
	var tokenMode atomic.Int32
	var userInfoMode atomic.Int32
	var lastNonce atomic.Value
	lastNonce.Store("expected-nonce-r2")

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			switch tokenMode.Load() {
			case 0:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "tok-valid-r2",
					"token_type":   "Bearer",
					"expires_in":   15, // triggers clamp to 3600
					"id_token":     r2MakeIDToken(t, lastNonce.Load().(string)),
				})
			case 1:
				w.WriteHeader(http.StatusBadGateway)
			case 2:
				_, _ = w.Write([]byte("{invalid-json"))
			case 3:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": ""})
			case 4:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok\nbad", "token_type": "Bearer"})
			case 5:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-mac", "token_type": "MAC"})
			case 6:
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-big-id", "id_token": strings.Repeat("a", maxOAuthIDTokenLen+1)})
			case 7:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": "tok-huge-ttl",
					"token_type":   "Bearer",
					"expires_in":   maxOAuthSessionTTL + 5000,
					"id_token":     r2MakeIDToken(t, lastNonce.Load().(string)),
				})
			}
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			switch userInfoMode.Load() {
			case 0:
				_ = json.NewEncoder(w).Encode(map[string]any{"email": "Host@Example.Test", "email_verified": true})
			case 1:
				w.WriteHeader(http.StatusUnauthorized)
			case 2:
				_, _ = w.Write([]byte("{bad"))
			case 3:
				_ = json.NewEncoder(w).Encode(map[string]any{"email": "host@example.test", "email_verified": false})
			case 4:
				_ = json.NewEncoder(w).Encode(map[string]any{"email": "not-an-email", "email_verified": true})
			case 5:
				_ = json.NewEncoder(w).Encode(map[string]any{"email": strings.Repeat("a", maxOAuthEmailLen) + "@x.test", "email_verified": true})
			}
		case "/revoke":
			revokeCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError) // best-effort must tolerate failures
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer oauthSrv.Close()

	g := r2NewTestOAuth(t, now, oauthSrv.URL+"/token", oauthSrv.URL+"/userinfo", oauthSrv.URL+"/revoke")
	ctx := context.Background()

	// openJSONWithAAD error matrix.
	var dst map[string]any
	stateSealed, err := g.sealJSONWithAAD(oauthStatePayload{State: "s1", CodeVerifier: "v1"}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	rawState, _ := base64.RawURLEncoding.DecodeString(stateSealed)
	rawState[len(rawState)-1] ^= 0x01
	bitFlipped := base64.RawURLEncoding.EncodeToString(rawState)
	shortCipher := base64.RawURLEncoding.EncodeToString(make([]byte, g.aead.NonceSize()))
	for _, tc := range []struct {
		name string
		val  string
		aad  string
	}{
		{"empty", "", oauthAADState},
		{"oversized", strings.Repeat("a", maxOAuthCookieLen+1), oauthAADState},
		{"contains_space", "abc def", oauthAADState},
		{"bad_base64", "!!!", oauthAADState},
		{"too_short", shortCipher, oauthAADState},
		{"wrong_aad", stateSealed, oauthAADSession},
		{"bit_flipped", bitFlipped, oauthAADState},
	} {
		t.Run("open_"+tc.name, func(t *testing.T) {
			if err := g.openJSONWithAAD(tc.val, &dst, tc.aad); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// ReadSession 30s expiry skew boundary and field validation.
	sealSess := func(s GoogleOAuthSession) *http.Request {
		t.Helper()
		val, err := g.sealJSONWithAAD(s, oauthAADSession)
		if err != nil {
			t.Fatalf("seal session: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
		return req
	}
	if _, ok := g.ReadSession(nil); ok {
		t.Fatal("expected nil request ReadSession false")
	}
	if _, ok := g.ReadSession(sealSess(GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok", ExpiresAt: now.Unix() + 30})); ok {
		t.Fatal("expected ReadSession false at exact +30s skew boundary")
	}
	if sess, ok := g.ReadSession(sealSess(GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok", ExpiresAt: now.Unix() + 31})); !ok || sess.Email != "a@example.test" {
		t.Fatalf("expected ReadSession true at +31s, got sess=%+v ok=%v", sess, ok)
	}
	if _, ok := g.ReadSession(sealSess(GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok\r\n", ExpiresAt: now.Unix() + 300})); ok {
		t.Fatal("expected unsafe token rejected in ReadSession")
	}
	if _, ok := g.ReadSession(sealSess(GoogleOAuthSession{Email: strings.Repeat("a", maxOAuthEmailLen+1), AccessToken: "tok", ExpiresAt: now.Unix() + 300})); ok {
		t.Fatal("expected oversized email rejected in ReadSession")
	}
	reqWrongAAD := httptest.NewRequest(http.MethodGet, "/", nil)
	reqWrongAAD.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: stateSealed})
	if _, ok := g.ReadSession(reqWrongAAD); ok {
		t.Fatal("expected state cookie rejected as session cookie")
	}

	// verifyIDTokenNonce edge cases.
	validIDTok := r2MakeIDToken(t, "nonce-ok")
	if err := verifyIDTokenNonce(validIDTok, "nonce-ok"); err != nil {
		t.Fatalf("expected valid nonce, got %v", err)
	}
	for _, tc := range []struct {
		name  string
		tok   string
		nonce string
	}{
		{"empty_tok", "", "n"},
		{"oversized_tok", strings.Repeat("a", maxOAuthIDTokenLen+1), "n"},
		{"unsafe_char", "a.b.c\n", "n"},
		{"two_parts", "a.b", "n"},
		{"empty_middle", "a..c", "n"},
		{"bad_b64_payload", "a.!!!.c", "n"},
		{"bad_json_payload", "a." + base64.RawURLEncoding.EncodeToString([]byte("{")) + ".c", "n"},
		{"empty_claim_nonce", r2MakeIDToken(t, ""), "n"},
		{"oversized_claim_nonce", r2MakeIDToken(t, strings.Repeat("n", maxOAuthStateLen+1)), strings.Repeat("n", maxOAuthStateLen+1)},
		{"mismatch", validIDTok, "nonce-wrong"},
	} {
		t.Run("nonce_"+tc.name, func(t *testing.T) {
			if err := verifyIDTokenNonce(tc.tok, tc.nonce); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}

	// exchangeCode and fetchUserEmail error matrices.
	for mode := int32(1); mode <= 6; mode++ {
		tokenMode.Store(mode)
		if _, err := g.exchangeCode(ctx, "code", g.cfg.RedirectURL, "verifier"); err == nil {
			t.Fatalf("expected exchangeCode error for mode %d", mode)
		}
	}
	tokenMode.Store(0)
	for mode := int32(1); mode <= 5; mode++ {
		userInfoMode.Store(mode)
		if _, err := g.fetchUserEmail(ctx, "tok-valid-r2"); err == nil {
			t.Fatalf("expected fetchUserEmail error for mode %d", mode)
		}
	}
	userInfoMode.Store(0)

	// HandleStart rejects invalid AuthURL scheme.
	badAuthG := r2NewTestOAuth(t, now, oauthSrv.URL+"/token", oauthSrv.URL+"/userinfo", oauthSrv.URL+"/revoke")
	badAuthG.cfg.AuthURL = "javascript://example.test/auth"
	rec := httptest.NewRecorder()
	badAuthG.HandleStart(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/start", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 for invalid AuthURL scheme, got %d", rec.Code)
	}

	// HandleCallback nonce mismatch revokes best-effort and clears state cookie.
	sealedValidState, err := g.sealJSONWithAAD(oauthStatePayload{
		State:        "state-r2",
		Nonce:        "expected-nonce-r2",
		CodeVerifier: "verifier-r2",
		ReturnTo:     "/host",
		ExpiresAt:    now.Add(5 * time.Minute).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}
	beforeRevoke := revokeCalls.Load()
	lastNonce.Store("different-nonce")
	cbReq := httptest.NewRequest(http.MethodGet, "/callback?state=state-r2&code=code-r2", nil)
	cbReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedValidState})
	cbRec := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/host?oauth_error=nonce_mismatch" {
		t.Fatalf("expected nonce_mismatch redirect, got code=%d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	if revokeCalls.Load() <= beforeRevoke {
		t.Fatal("expected best-effort token revoke on nonce mismatch")
	}

	// HandleCallback oversized code rejected cleanly.
	bigCodeReq := httptest.NewRequest(http.MethodGet, "/callback?state=state-r2&code="+strings.Repeat("c", maxOAuthCodeLen+1), nil)
	bigCodeReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedValidState})
	bigCodeRec := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(bigCodeRec, bigCodeReq)
	if bigCodeRec.Header().Get("Location") != "/host?oauth_error=invalid_code" {
		t.Fatalf("expected invalid_code redirect, got %q", bigCodeRec.Header().Get("Location"))
	}

	// HandleCallback TTL clamping for oversized expires_in.
	lastNonce.Store("expected-nonce-r2")
	tokenMode.Store(7)
	clampReq := httptest.NewRequest(http.MethodGet, "/callback?state=state-r2&code=code-r2", nil)
	clampReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedValidState})
	clampRec := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(clampRec, clampReq)
	if clampRec.Header().Get("Location") != "/host?oauth=connected" {
		t.Fatalf("expected connected redirect, got %q", clampRec.Header().Get("Location"))
	}
	var clampedMaxAge int
	for _, c := range clampRec.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			clampedMaxAge = c.MaxAge
		}
	}
	if clampedMaxAge != maxOAuthSessionTTL {
		t.Fatalf("expected MaxAge clamped to %d, got %d", maxOAuthSessionTTL, clampedMaxAge)
	}
	tokenMode.Store(0)

	// HandleCallback empty state/verifier in sealed payload.
	emptyPayloadState, _ := g.sealJSONWithAAD(oauthStatePayload{
		State:        "   ",
		CodeVerifier: "",
		ReturnTo:     "/host",
		ExpiresAt:    now.Add(time.Minute).Unix(),
	}, oauthAADState)
	emptyReq := httptest.NewRequest(http.MethodGet, "/callback?state=x&code=y", nil)
	emptyReq.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: emptyPayloadState})
	emptyRec := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(emptyRec, emptyReq)
	if emptyRec.Header().Get("Location") != "/host?oauth_error=invalid_state" {
		t.Fatalf("expected invalid_state redirect, got %q", emptyRec.Header().Get("Location"))
	}

	// HandleDisconnect skips revoke for tampered cookie and tolerates 500 from revoke endpoint.
	beforeRevoke = revokeCalls.Load()
	discBad := httptest.NewRecorder()
	discBadReq := httptest.NewRequest(http.MethodPost, "/disconnect", nil)
	discBadReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: bitFlipped})
	g.HandleDisconnect().ServeHTTP(discBad, discBadReq)
	if discBad.Code != http.StatusOK || revokeCalls.Load() != beforeRevoke {
		t.Fatalf("expected 200 without revoke for tampered cookie, got code=%d revokes=%d", discBad.Code, revokeCalls.Load()-beforeRevoke)
	}

	// Helper edge cases.
	if sanitizeHostHeader("evil.test@good.test") != "" || sanitizeHostHeader("good.test/path") != "" || sanitizeHostHeader("bad\r\nhost") != "" {
		t.Fatal("expected unsafe host headers rejected")
	}
	if got := sanitizeHostHeader("first.example.test, second.example.test"); got != "first.example.test" {
		t.Fatalf("expected first host picked, got %q", got)
	}
	if sanitizeReturnTo("//evil.test") != "/" || sanitizeReturnTo("/host?x=1") != "/" || sanitizeReturnTo("/host") != "/host" {
		t.Fatal("sanitizeReturnTo boundary mismatch")
	}
	if sanitizeOAuthError(strings.Repeat("a", 65)) != "oauth_error" || sanitizeOAuthError("<script>") != "oauth_error" || sanitizeOAuthError("err_1-2.ok") != "err_1-2.ok" {
		t.Fatal("sanitizeOAuthError boundary mismatch")
	}
	if constantTimeEqualFold("", "") || constantTimeEqualFold("a@x.test", " ") || !constantTimeEqualFold(" A@X.Test ", "a@x.test") {
		t.Fatal("constantTimeEqualFold boundary mismatch")
	}

	// Concurrent HandleStart, HandleCallback, ReadSession, HandleDisconnect race test.
	var rwg sync.WaitGroup
	for gIdx := 0; gIdx < 10; gIdx++ {
		rwg.Add(1)
		go func(id int) {
			defer rwg.Done()
			for i := 0; i < 20; i++ {
				startRec := httptest.NewRecorder()
				startReq := httptest.NewRequest(http.MethodGet, "/start?return_to=/host", nil)
				g.HandleStart(nil).ServeHTTP(startRec, startReq)
				if startRec.Code != http.StatusFound {
					t.Errorf("HandleStart code=%d", startRec.Code)
					continue
				}
				loc, err := url.Parse(startRec.Header().Get("Location"))
				if err != nil {
					t.Errorf("parse start Location: %v", err)
					continue
				}
				var stateCookie *http.Cookie
				for _, c := range startRec.Result().Cookies() {
					if c.Name == oauthStateCookieName {
						stateCookie = c
					}
				}
				if stateCookie == nil {
					t.Errorf("missing state cookie")
					continue
				}
				if (id+i)%2 == 0 {
					// Mismatched state path.
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, "/callback?state=wrong&code=c", nil)
					req.AddCookie(stateCookie)
					g.HandleCallback(nil).ServeHTTP(rec, req)
					if rec.Code != http.StatusFound {
						t.Errorf("HandleCallback mismatch code=%d", rec.Code)
					}
				} else {
					// Verify ReadSession + HandleDisconnect on forged/tampered cookie.
					_ = loc.Query().Get("state")
					req := httptest.NewRequest(http.MethodPost, "/disconnect", nil)
					req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: stateCookie.Value})
					_, ok := g.ReadSession(req)
					if ok {
						t.Errorf("state cookie must not decrypt as session cookie")
					}
					rec := httptest.NewRecorder()
					g.HandleDisconnect().ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						t.Errorf("HandleDisconnect code=%d", rec.Code)
					}
				}
			}
		}(gIdx)
	}
	rwg.Wait()
}

// Deterministic benchmarks (fixed clocks, in-memory keys/tokens, zero network I/O).

func BenchmarkR2DeriveSubkey(b *testing.B) {
	master := []byte("synthetic-benchmark-master-secret-key")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = DeriveSubkey(master, subkeyLabelSessionHMAC)
	}
}

func BenchmarkR2SignerOperations(b *testing.B) {
	base := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("synthetic-benchmark-session-secret")
	if err != nil {
		b.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }
	hostTok := s.SignHost("BENCH1")
	playerTok := s.SignPlayer("BENCH1", "player_42")
	invalidTok := hostTok[:len(hostTok)-1] + "0"
	if invalidTok == hostTok {
		invalidTok = hostTok[:len(hostTok)-1] + "1"
	}

	b.Run("SignHost", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = s.SignHost("BENCH1")
		}
	})
	b.Run("VerifyHost", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, ok := s.VerifyAt(hostTok, "BENCH1", base); !ok {
				b.Fatal("expected valid host token")
			}
		}
	})
	b.Run("SignPlayer", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = s.SignPlayer("BENCH1", "player_42")
		}
	})
	b.Run("VerifyPlayer", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, ok := s.VerifyAt(playerTok, "BENCH1", base); !ok {
				b.Fatal("expected valid player token")
			}
		}
	})
	b.Run("VerifyHostInvalidMAC", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, _, ok := s.VerifyAt(invalidTok, "BENCH1", base); ok {
				b.Fatal("expected invalid host token")
			}
		}
	})
	b.Run("VerifyHostParallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, _, ok := s.VerifyAt(hostTok, "BENCH1", base); !ok {
					b.Fatal("expected valid host token")
				}
			}
		})
	})
}

func BenchmarkR2ProxyAssertion(b *testing.B) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	secret := []byte("synthetic-benchmark-proxy-secret")
	jwt := "eyJhbGciOiJFUzI1NiIsImtpZCI6ImtpZC0xIn0.eyJzdWIiOiIxMjMifQ.c2ln"
	auth := SignProxyAssertion(secret, jwt, now)
	expiredAt := now.Add(120 * time.Second)

	b.Run("Sign", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = SignProxyAssertion(secret, jwt, now)
		}
	})
	b.Run("VerifyValid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if !VerifyProxyAssertion(secret, jwt, auth, now) {
				b.Fatal("expected valid proxy assertion")
			}
		}
	})
	b.Run("VerifyExpired", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if VerifyProxyAssertion(secret, jwt, auth, expiredAt) {
				b.Fatal("expected expired proxy assertion")
			}
		}
	})
}

func BenchmarkR2IAPVerifyToken(b *testing.B) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	priv := r2MustES256Key(b)
	kid := "bench-kid-1"
	aud := "/projects/12345/global/backendServices/1"
	v := r2NewSeededIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, nil, now)
	ctx := context.Background()

	hdr := map[string]any{"alg": "ES256", "kid": kid}
	validTok := r2SignES256JWT(b, priv, hdr, map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   "accounts.google.com:1",
		"email": "admin@example.test",
		"iat":   now.Unix() - 10,
		"exp":   now.Unix() + 600,
	})
	expiredTok := r2SignES256JWT(b, priv, hdr, map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   "accounts.google.com:1",
		"email": "admin@example.test",
		"iat":   now.Unix() - 600,
		"exp":   now.Unix() - 120,
	})
	parts := strings.Split(validTok, ".")
	sigBytes, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sigBytes[0] ^= 0x01
	invalidSigTok := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sigBytes)

	b.Run("Valid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, validTok, now); err != nil {
				b.Fatalf("VerifyToken: %v", err)
			}
		}
	})
	b.Run("InvalidSig", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, invalidSigTok, now); !errors.Is(err, ErrIAPInvalidToken) {
				b.Fatalf("expected ErrIAPInvalidToken, got %v", err)
			}
		}
	})
	b.Run("Expired", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, expiredTok, now); !errors.Is(err, ErrIAPInvalidToken) {
				b.Fatalf("expected ErrIAPInvalidToken, got %v", err)
			}
		}
	})
	b.Run("Malformed", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := v.VerifyToken(ctx, "not-a-jwt", now); !errors.Is(err, ErrIAPInvalidToken) {
				b.Fatalf("expected ErrIAPInvalidToken, got %v", err)
			}
		}
	})
	b.Run("ValidParallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := v.VerifyToken(ctx, validTok, now); err != nil {
					b.Fatalf("VerifyToken: %v", err)
				}
			}
		})
	})
}

func BenchmarkR2GoogleOAuthCookieAndNonce(b *testing.B) {
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "bench-client-id",
		ClientSecret: "bench-client-secret",
		CookieKey:    []byte("synthetic-benchmark-oauth-key-0001"),
	})
	if err != nil {
		b.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }

	sess := GoogleOAuthSession{
		Email:       "admin@example.test",
		AccessToken: "synthetic-access-token-value",
		ExpiresAt:   now.Add(time.Hour).Unix(),
	}
	sealedValid, err := g.sealJSONWithAAD(sess, oauthAADSession)
	if err != nil {
		b.Fatalf("sealJSONWithAAD: %v", err)
	}
	sealedExpired, err := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "admin@example.test",
		AccessToken: "synthetic-access-token-value",
		ExpiresAt:   now.Add(20 * time.Second).Unix(),
	}, oauthAADSession)
	if err != nil {
		b.Fatalf("sealJSONWithAAD expired: %v", err)
	}

	reqValid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqValid.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedValid})
	reqExpired := httptest.NewRequest(http.MethodGet, "/", nil)
	reqExpired.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedExpired})
	reqInvalid := httptest.NewRequest(http.MethodGet, "/", nil)
	reqInvalid.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "malformed-cookie-value"})

	idTok := r2MakeIDToken(b, "bench-nonce-value")

	b.Run("SealJSONWithAAD", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := g.sealJSONWithAAD(sess, oauthAADSession); err != nil {
				b.Fatalf("seal: %v", err)
			}
		}
	})
	b.Run("OpenJSONWithAADValid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var out GoogleOAuthSession
			if err := g.openJSONWithAAD(sealedValid, &out, oauthAADSession); err != nil {
				b.Fatalf("open: %v", err)
			}
		}
	})
	b.Run("OpenJSONWithAADWrongAAD", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			var out GoogleOAuthSession
			if err := g.openJSONWithAAD(sealedValid, &out, oauthAADState); err == nil {
				b.Fatal("expected AAD mismatch error")
			}
		}
	})
	b.Run("ReadSessionValid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := g.ReadSession(reqValid); !ok {
				b.Fatal("expected valid session")
			}
		}
	})
	b.Run("ReadSessionExpiredSkew", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := g.ReadSession(reqExpired); ok {
				b.Fatal("expected expired session")
			}
		}
	})
	b.Run("ReadSessionInvalid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, ok := g.ReadSession(reqInvalid); ok {
				b.Fatal("expected invalid session")
			}
		}
	})
	b.Run("VerifyIDTokenNonceValid", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := verifyIDTokenNonce(idTok, "bench-nonce-value"); err != nil {
				b.Fatalf("verifyIDTokenNonce: %v", err)
			}
		}
	})
	b.Run("VerifyIDTokenNonceMismatch", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := verifyIDTokenNonce(idTok, "other-nonce"); err == nil {
				b.Fatal("expected nonce mismatch")
			}
		}
	})
}

func BenchmarkR2ProxyAndHTTPSHelpers(b *testing.B) {
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	req.RemoteAddr = "100.64.10.20:8080"
	req.Header.Set("X-Forwarded-Proto", "https, http")

	b.Run("IsTrustedProxyAddrCGNAT", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = IsTrustedProxyAddr("100.64.10.20:8080")
		}
	})
	b.Run("IsHTTPSProxy", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = IsHTTPS(req)
		}
	})
}
