package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIAPHardenR76ParseAdminEmailsAndNewVerifierIsolation(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"empty", "", nil},
		{"commas_and_spaces_only", " ,  ,\t, ", nil},
		{"dedup_case_insensitive", "Admin@Example.INVALID, admin@example.invalid, HOST@example.invalid", []string{"admin@example.invalid", "host@example.invalid"}},
		{"drops_invalid_runes_and_spaces", "ok@example.invalid,bad space@example.invalid,bad\x00@example.invalid,bad\u200b@example.invalid,bad\xff@example.invalid", []string{"ok@example.invalid"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseAdminEmails(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("ParseAdminEmails(%q) len = %d, want %d (%v)", tc.raw, len(got), len(tc.want), got)
			}
			for _, w := range tc.want {
				if _, ok := got[w]; !ok {
					t.Errorf("missing expected email %q in %v", w, got)
				}
			}
		})
	}

	// NewIAPVerifier defaults empty JWKURL and isolates AdminEmails map and ProxySharedSecret slice.
	admins := map[string]struct{}{
		"  Admin@Example.INVALID  ": {},
		"bad\x7f@example.invalid":   {},
	}
	secret := []byte("dummy-proxy-secret-r76")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r76-a, aud-r76-b",
		AdminEmails:       admins,
		JWKURL:            "   ",
		ProxySharedSecret: secret,
	})
	if v.cfg.JWKURL != DefaultIAPJWKURL {
		t.Fatalf("default JWKURL = %q, want %q", v.cfg.JWKURL, DefaultIAPJWKURL)
	}

	// Mutate caller inputs after construction.
	delete(admins, "  Admin@Example.INVALID  ")
	admins["attacker@example.invalid"] = struct{}{}
	for i := range secret {
		secret[i] = 0x55
	}

	if !v.IsAllowedEmail("admin@example.invalid") {
		t.Fatal("expected sanitized admin email to remain allowed after caller map mutation")
	}
	if v.IsAllowedEmail("attacker@example.invalid") {
		t.Fatal("caller map mutation leaked into verifier allowlist")
	}
	now := time.Unix(1_770_000_000, 0).UTC()
	sig := SignProxyAssertion([]byte("dummy-proxy-secret-r76"), "dummy-jwt-r76", now)
	if !verifyProxyAssertionWithKey(v.proxyKey, "dummy-jwt-r76", sig, now) {
		t.Fatal("caller secret mutation corrupted verifier proxy key")
	}
}

func TestIAPHardenR76ProxyAssertionBoundariesTable(t *testing.T) {
	secret := []byte("dummy-proxy-secret-r76")
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	base := time.Unix(1_770_000_000, 0).UTC()
	validJWT := "header.payload.sig-r76"
	validSig := SignProxyAssertion(secret, validJWT, base)
	if validSig == "" {
		t.Fatal("SignProxyAssertion returned empty string")
	}

	// SignProxyAssertion negative/boundary inputs.
	signCases := []struct {
		name   string
		secret []byte
		jwt    string
		now    time.Time
		wantOK bool
	}{
		{"empty_secret", nil, validJWT, base, false},
		{"empty_jwt", secret, "   ", base, false},
		{"jwt_exact_max_len", secret, strings.Repeat("x", maxIAPTokenLen), base, true},
		{"jwt_over_max_len", secret, strings.Repeat("x", maxIAPTokenLen+1), base, false},
		{"jwt_with_space", secret, "a b", base, false},
		{"jwt_with_format_rune", secret, "a\u200bb", base, false},
		{"epoch_zero", secret, validJWT, time.Unix(0, 0).UTC(), false},
		{"negative_unix", secret, validJWT, time.Unix(-10, 0).UTC(), false},
		{"unix_one", secret, validJWT, time.Unix(1, 0).UTC(), true},
	}
	for _, tc := range signCases {
		t.Run("sign_"+tc.name, func(t *testing.T) {
			got := SignProxyAssertion(tc.secret, tc.jwt, tc.now)
			if (got != "") != tc.wantOK {
				t.Fatalf("SignProxyAssertion() ok = %v, want %v (got=%q)", got != "", tc.wantOK, got)
			}
		})
	}

	parts := strings.Split(validSig, ".")
	verifyCases := []struct {
		name      string
		key       []byte
		jwt       string
		proxyAuth string
		now       time.Time
		want      bool
	}{
		{"exact_match", proxyKey, validJWT, validSig, base, true},
		{"skew_plus_60s_ok", proxyKey, validJWT, validSig, base.Add(proxyAuthMaxSkewSec * time.Second), true},
		{"skew_plus_61s_fail", proxyKey, validJWT, validSig, base.Add((proxyAuthMaxSkewSec + 1) * time.Second), false},
		{"skew_minus_60s_ok", proxyKey, validJWT, validSig, base.Add(-proxyAuthMaxSkewSec * time.Second), true},
		{"skew_minus_61s_fail", proxyKey, validJWT, validSig, base.Add(-(proxyAuthMaxSkewSec + 1) * time.Second), false},
		{"empty_key", nil, validJWT, validSig, base, false},
		{"empty_jwt", proxyKey, "", validSig, base, false},
		{"empty_auth", proxyKey, validJWT, "", base, false},
		{"auth_over_max_len", proxyKey, validJWT, strings.Repeat("a", maxProxyAuthLen+1), base, false},
		{"jwt_over_max_len", proxyKey, strings.Repeat("x", maxIAPTokenLen+1), validSig, base, false},
		{"extra_dot_segment", proxyKey, validJWT, validSig + ".extra", base, false},
		{"leading_zero_ts", proxyKey, validJWT, "0" + validSig, base, false},
		{"uppercase_hex_mac", proxyKey, validJWT, parts[0] + "." + strings.ToUpper(parts[1]), base, false},
		{"short_mac", proxyKey, validJWT, parts[0] + "." + parts[1][:62], base, false},
		{"non_numeric_ts", proxyKey, validJWT, "abc." + parts[1], base, false},
		{"now_epoch_zero", proxyKey, validJWT, validSig, time.Unix(0, 0).UTC(), false},
	}
	for _, tc := range verifyCases {
		t.Run("verify_"+tc.name, func(t *testing.T) {
			if got := verifyProxyAssertionWithKey(tc.key, tc.jwt, tc.proxyAuth, tc.now); got != tc.want {
				t.Fatalf("verifyProxyAssertionWithKey() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIAPHardenR76LowerHexSkewAndSingleHeaderHelpers(t *testing.T) {
	hexCases := []struct {
		in   string
		want bool
	}{
		{"", true},
		{"0123456789abcdef", true},
		{"ABCDEF", false},
		{"0123g", false},
		{"/", false},
		{":", false},
		{"`", false},
		{"a ", false},
		{"é", false},
	}
	for _, tc := range hexCases {
		if got := isLowerHex(tc.in); got != tc.want {
			t.Fatalf("isLowerHex(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	// Clock skew overflow guards and exact boundary comparisons.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64+29, 30) {
		t.Fatal("isExpiredWithSkew underflow guard failed")
	}
	if !isExpiredWithSkew(100-30, 100, 30) {
		t.Fatal("isExpiredWithSkew should treat exp == now-30 as expired")
	}
	if isExpiredWithSkew(100-29, 100, 30) {
		t.Fatal("isExpiredWithSkew should treat exp == now-29 as valid")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64-29, 30) {
		t.Fatal("isFutureWithSkew overflow guard failed")
	}
	if isFutureWithSkew(100+30, 100, 30) {
		t.Fatal("isFutureWithSkew should allow ts == now+30")
	}
	if !isFutureWithSkew(100+31, 100, 30) {
		t.Fatal("isFutureWithSkew should reject ts == now+31")
	}

	// singleHeaderValue duplicate/blank handling.
	headerCases := []struct {
		name    string
		values  []string
		wantVal string
		wantOK  bool
	}{
		{"absent", nil, "", true},
		{"only_blanks", []string{"", "   ", "\t"}, "", true},
		{"single_with_blank", []string{"  ", " tok-r76 ", ""}, "tok-r76", true},
		{"two_identical_nonempty", []string{"tok-r76", "tok-r76"}, "", false},
		{"two_distinct_nonempty", []string{"tok-a", "tok-b"}, "", false},
	}
	if val, ok := singleHeaderValue(nil, IAPAssertionHeader); val != "" || !ok {
		t.Fatalf("singleHeaderValue(nil) = (%q, %v), want (\"\", true)", val, ok)
	}
	for _, tc := range headerCases {
		t.Run("hdr_"+tc.name, func(t *testing.T) {
			h := make(http.Header)
			for _, v := range tc.values {
				h.Add(IAPAssertionHeader, v)
			}
			val, ok := singleHeaderValue(h, IAPAssertionHeader)
			if val != tc.wantVal || ok != tc.wantOK {
				t.Fatalf("singleHeaderValue() = (%q, %v), want (%q, %v)", val, ok, tc.wantVal, tc.wantOK)
			}
		})
	}
}

func TestIAPHardenR76VerifyRequestAndTokenBoundaries(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	signJWT := func(headerJSON, payloadJSON string) string {
		h := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
		p := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
		input := h + "." + p
		digest := sha256.Sum256([]byte(input))
		r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
		if err != nil {
			t.Fatalf("ecdsa.Sign: %v", err)
		}
		sig := make([]byte, 64)
		r.FillBytes(sig[:32])
		s.FillBytes(sig[32:])
		return input + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	now := time.Unix(1_770_000_000, 0).UTC()
	secret := []byte("dummy-proxy-secret-r76")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-one, aud-two , aud-three",
		AdminEmails:       ParseAdminEmails("admin@example.invalid"),
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }
	v.keys["kid-r76"] = &key.PublicKey
	v.fetchedAt = now

	// Duplicate direct header, duplicate proxy headers, partial proxy headers.
	reqCases := []struct {
		name    string
		build   func() *http.Request
		wantErr error
	}{
		{
			name:    "nil_request",
			build:   func() *http.Request { return nil },
			wantErr: ErrIAPMissingHeader,
		},
		{
			name: "duplicate_iap_header",
			build: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Add(IAPAssertionHeader, "tok-a")
				r.Header.Add(IAPAssertionHeader, "tok-b")
				return r
			},
			wantErr: ErrIAPInvalidToken,
		},
		{
			name: "duplicate_proxy_jwt_header",
			build: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Add(ProxyIAPAssertionHeader, "tok-a")
				r.Header.Add(ProxyIAPAssertionHeader, "tok-b")
				r.Header.Set(ProxyAuthHeader, "sig-r76")
				return r
			},
			wantErr: ErrIAPInvalidProxyAuth,
		},
		{
			name: "proxy_jwt_without_auth",
			build: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set(ProxyIAPAssertionHeader, "tok-a")
				return r
			},
			wantErr: ErrIAPMissingHeader,
		},
		{
			name: "proxy_auth_without_jwt",
			build: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set(ProxyAuthHeader, "sig-r76")
				return r
			},
			wantErr: ErrIAPMissingHeader,
		},
	}
	for _, tc := range reqCases {
		t.Run("req_"+tc.name, func(t *testing.T) {
			_, err := v.VerifyRequest(context.Background(), tc.build())
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyRequest() err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	validHdr := `{"alg":"ES256","kid":"kid-r76"}`
	nowUnix := strconv.FormatInt(now.Unix(), 10)
	expUnix := strconv.FormatInt(now.Unix()+120, 10)

	tokCases := []struct {
		name    string
		token   string
		wantErr error
	}{
		{
			name:    "valid_second_audience",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-two","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: nil,
		},
		{
			name:    "token_over_max_len",
			token:   strings.Repeat("a", maxIAPTokenLen+1),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "header_crit_rejected",
			token:   signJWT(`{"alg":"ES256","kid":"kid-r76","crit":["exp"]}`, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "alg_not_es256",
			token:   signJWT(`{"alg":"RS256","kid":"kid-r76"}`, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "kid_over_max_len",
			token:   signJWT(`{"alg":"ES256","kid":"`+strings.Repeat("k", maxIAPKidLen+1)+`"}`, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "wrong_audience",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-other","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidAudience,
		},
		{
			name:    "exp_equal_iat",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+nowUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "nbf_negative",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"nbf":-1,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "nbf_ge_exp",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"nbf":`+expUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "nbf_future_beyond_skew",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"nbf":`+strconv.FormatInt(now.Unix()+31, 10)+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPInvalidToken,
		},
		{
			name:    "unauthorized_email_returns_identity",
			token:   signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-one","email":"guest@example.invalid","sub":"sub-2","iat":`+nowUnix+`,"exp":`+expUnix+`}`),
			wantErr: ErrIAPUnauthorized,
		},
	}

	for _, tc := range tokCases {
		t.Run("tok_"+tc.name, func(t *testing.T) {
			ident, err := v.VerifyToken(context.Background(), tc.token, now)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("VerifyToken() err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && (ident == nil || !ident.IsAdmin || ident.Email != "admin@example.invalid") {
				t.Fatalf("unexpected identity: %+v", ident)
			}
			if errors.Is(tc.wantErr, ErrIAPUnauthorized) && (ident == nil || ident.IsAdmin || ident.Email != "guest@example.invalid") {
				t.Fatalf("unexpected unauthorized identity: %+v", ident)
			}
		})
	}

	// Concurrent VerifyRequest + SignProxyAssertion race test.
	validTok := signJWT(validHdr, `{"iss":"https://cloud.google.com/iap","aud":"aud-three","email":"admin@example.invalid","sub":"sub-1","iat":`+nowUnix+`,"exp":`+expUnix+`}`)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 30 {
				sig := SignProxyAssertion(secret, validTok, now)
				if !VerifyProxyAssertion(secret, validTok, sig, now) {
					t.Errorf("VerifyProxyAssertion failed in race loop")
				}
				r := httptest.NewRequest(http.MethodGet, "/", nil)
				r.Header.Set(ProxyIAPAssertionHeader, validTok)
				r.Header.Set(ProxyAuthHeader, sig)
				if _, err := v.VerifyRequest(context.Background(), r); err != nil {
					t.Errorf("VerifyRequest failed in race loop: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
