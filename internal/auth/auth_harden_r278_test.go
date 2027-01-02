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
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type r278RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r278RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r278NewECKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	return k
}

func r278JWKEntry(kid, use, alg string, pub *ecdsa.PublicKey) map[string]any {
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)
	return map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": use,
		"alg": alg,
		"x":   base64.RawURLEncoding.EncodeToString(xBytes),
		"y":   base64.RawURLEncoding.EncodeToString(yBytes),
	}
}

func r278SignJWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(unsigned))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign jwt: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r278FakeIDToken(t *testing.T, payloadJSON string) string {
	t.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	pay := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	sig := base64.RawURLEncoding.EncodeToString([]byte("stub-sig"))
	return hdr + "." + pay + "." + sig
}

func r278JSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestAuthHardenR278StrictJSONAndIAPFetchRequestErrors(t *testing.T) {
	// decodeStrictJSONObject malformed/truncated/non-object/trailing/casing cases.
	badInputs := []struct {
		name  string
		raw   []byte
		canon []string
	}{
		{"invalid_utf8", []byte{0x7b, 0xff, 0x7d}, nil},
		{"array_root", []byte(`[]`), nil},
		{"string_root", []byte(`"text"`), nil},
		{"number_root", []byte(`123`), nil},
		{"null_root", []byte(`null`), nil},
		{"truncated_after_comma", []byte(`{"a":1,`), nil},
		{"truncated_missing_brace", []byte(`{"a":1`), nil},
		{"truncated_bad_value", []byte(`{"a":}`), nil},
		{"non_string_key", []byte(`{1:2}`), nil},
		{"duplicate_key", []byte(`{"alg":"ES256","alg":"ES256"}`), []string{"alg"}},
		{"non_canonical_key", []byte(`{"Alg":"ES256"}`), []string{"alg"}},
		{"trailing_object", []byte(`{"a":1} {"b":2}`), nil},
		{"trailing_scalar", []byte(`{"a":1} true`), nil},
	}
	for _, tc := range badInputs {
		var dst map[string]any
		if err := decodeStrictJSONObject(tc.raw, tc.canon, &dst); err == nil {
			t.Errorf("decodeStrictJSONObject(%s): expected error for %q, got nil", tc.name, string(tc.raw))
		}
	}

	var validDst struct {
		Alg string `json:"alg"`
	}
	if err := decodeStrictJSONObject([]byte(`{"alg":"ES256"}`), []string{"alg"}, &validDst); err != nil || validDst.Alg != "ES256" {
		t.Fatalf("expected valid decode, got alg=%q err=%v", validDst.Alg, err)
	}

	// fetchAndStoreKeys with invalid control char in JWKURL returns request construction error.
	vBadURL := NewIAPVerifier(IAPConfig{
		Required: true,
		Audience: "/projects/1/apps/test",
		JWKURL:   "https://jwk.invalid/\x7fkey",
	})
	if err := vBadURL.fetchAndStoreKeys(context.Background()); err == nil {
		t.Fatal("expected error for JWKURL containing DEL control char")
	}

	// fetchAndStoreKeys filtering: optional use/alg, wrong use/alg, duplicate identical vs conflicting kid,
	// 33-byte coordinate, off-curve coordinate, and padded base64.
	kGood := r278NewECKey(t)
	kOpt := r278NewECKey(t)
	kConflictA := r278NewECKey(t)
	kConflictB := r278NewECKey(t)
	kBadUse := r278NewECKey(t)
	kBadAlg := r278NewECKey(t)

	dupEntry := r278JWKEntry("kid-same", "sig", "ES256", &kGood.PublicKey)
	optEntry := r278JWKEntry("kid-opt", "", "", &kOpt.PublicKey)
	conflict1 := r278JWKEntry("kid-clash", "sig", "ES256", &kConflictA.PublicKey)
	conflict2 := r278JWKEntry("kid-clash", "sig", "ES256", &kConflictB.PublicKey)
	conflict3 := r278JWKEntry("kid-clash", "sig", "ES256", &kConflictA.PublicKey)
	badUseEntry := r278JWKEntry("kid-enc", "enc", "ES256", &kBadUse.PublicKey)
	badAlgEntry := r278JWKEntry("kid-rs", "sig", "RS256", &kBadAlg.PublicKey)
	tooWideEntry := map[string]any{
		"kid": "kid-wide",
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(make([]byte, 33)),
		"y":   base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
	}
	offCurveEntry := map[string]any{
		"kid": "kid-offcurve",
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(big.NewInt(1).Bytes()),
		"y":   base64.RawURLEncoding.EncodeToString(big.NewInt(1).Bytes()),
	}
	paddedEntry := map[string]any{
		"kid": "kid-padded",
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.URLEncoding.EncodeToString(make([]byte, 31)),
		"y":   base64.URLEncoding.EncodeToString(make([]byte, 31)),
	}

	jwksBody, err := json.Marshal(map[string]any{
		"keys": []any{
			dupEntry, dupEntry,
			optEntry,
			conflict1, conflict2, conflict3,
			badUseEntry, badAlgEntry,
			tooWideEntry, offCurveEntry, paddedEntry,
		},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r278",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwk.invalid/r278",
	})
	v.httpClient = &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278JSONResponse(http.StatusOK, string(jwksBody)), nil
	})}
	if err := v.fetchAndStoreKeys(context.Background()); err != nil {
		t.Fatalf("fetchAndStoreKeys: %v", err)
	}
	v.mu.RLock()
	defer v.mu.RUnlock()
	if _, ok := v.keys["kid-same"]; !ok {
		t.Error("expected duplicate identical kid-same to be retained")
	}
	if _, ok := v.keys["kid-opt"]; !ok {
		t.Error("expected optional empty use/alg kid-opt to be retained")
	}
	for _, dropped := range []string{"kid-clash", "kid-enc", "kid-rs", "kid-wide", "kid-offcurve", "kid-padded"} {
		if _, ok := v.keys[dropped]; ok {
			t.Errorf("expected %s to be excluded from key map", dropped)
		}
	}

	// Empty keys with recorded lastRefreshErr returns lastRefreshErr when refreshKeys returns nil.
	vErr := NewIAPVerifier(IAPConfig{
		Required: true,
		Audience: "/projects/1/apps/r278",
		JWKURL:   "https://jwk.invalid/err",
	})
	sentinel := errors.New("r278 simulated transport outage")
	vErr.httpClient = &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, sentinel
	})}
	if _, err := vErr.getKey(context.Background(), "missing"); !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel refresh error, got %v", err)
	}
}

func TestAuthHardenR278IAPVerifyTokenBoundsAndEmailCanonicalization(t *testing.T) {
	priv := r278NewECKey(t)
	now := time.Unix(1800000000, 0).UTC()

	// Defensive copy on NewIAPVerifier: mutating caller inputs after construction has no effect.
	adminSet := map[string]struct{}{"  ADMIN@Example.Test  ": {}, "bad email@example.test": {}, "ctrl\n@example.test": {}}
	secret := []byte("r278-proxy-secret-material")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/9/apps/r278",
		AdminEmails:       adminSet,
		JWKURL:            "https://jwk.invalid/r278-bounds",
		ProxySharedSecret: secret,
	})
	v.now = func() time.Time { return now }
	v.keys["k1"] = &priv.PublicKey
	v.fetchedAt = now

	adminSet["intruder@example.test"] = struct{}{}
	secret[0] ^= 0xff
	if v.IsAllowedEmail("intruder@example.test") {
		t.Fatal("mutating caller AdminEmails map affected verifier")
	}
	if !v.IsAllowedEmail("admin@example.test") {
		t.Fatal("expected normalized admin email allowed")
	}
	if v.IsAllowedEmail("bad email@example.test") || v.IsAllowedEmail("ctrl\n@example.test") {
		t.Fatal("expected whitespace/control admin email entries ignored")
	}
	origSig := SignProxyAssertion([]byte("r278-proxy-secret-material"), "a.b.c", now)
	if !verifyProxyAssertionWithKey(v.proxyKey, "a.b.c", origSig, now) {
		t.Fatal("mutating caller ProxySharedSecret affected verifier")
	}

	makeTok := func(header, claims map[string]any) string {
		if header == nil {
			header = map[string]any{"alg": "ES256", "kid": "k1"}
		}
		return r278SignJWT(t, priv, header, claims)
	}
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/9/apps/r278",
			"sub":   "sub-r278",
			"email": "  ADMIN@Example.Test  ",
			"iat":   now.Unix() - 10,
			"exp":   now.Unix() + 120,
		}
	}

	// Leading/trailing ASCII spaces accepted and canonicalized.
	ident, err := v.VerifyToken(context.Background(), makeTok(nil, baseClaims()), now)
	if err != nil || ident == nil || ident.Email != "admin@example.test" || !ident.IsAdmin {
		t.Fatalf("expected valid canonicalized identity, got ident=%+v err=%v", ident, err)
	}

	cases := []struct {
		name    string
		header  map[string]any
		mutate  func(map[string]any)
		wantErr error
	}{
		{"crit_non_empty", map[string]any{"alg": "ES256", "kid": "k1", "crit": []string{"exp"}}, nil, ErrIAPInvalidToken},
		{"exp_equals_iat", nil, func(c map[string]any) { c["exp"] = c["iat"] }, ErrIAPInvalidToken},
		{"nbf_negative", nil, func(c map[string]any) { c["nbf"] = -1 }, ErrIAPInvalidToken},
		{"nbf_equals_exp", nil, func(c map[string]any) { c["nbf"] = c["exp"] }, ErrIAPInvalidToken},
		{"exp_skew_exact_reject", nil, func(c map[string]any) { c["iat"] = now.Unix() - 120; c["exp"] = now.Unix() - 30 }, ErrIAPInvalidToken},
		{"exp_skew_exact_accept", nil, func(c map[string]any) { c["iat"] = now.Unix() - 120; c["exp"] = now.Unix() - 29 }, nil},
		{"iat_skew_exact_accept", nil, func(c map[string]any) { c["iat"] = now.Unix() + 30; c["exp"] = now.Unix() + 120 }, nil},
		{"iat_skew_exact_reject", nil, func(c map[string]any) { c["iat"] = now.Unix() + 31; c["exp"] = now.Unix() + 120 }, ErrIAPInvalidToken},
		{"nbf_skew_exact_accept", nil, func(c map[string]any) { c["nbf"] = now.Unix() + 30 }, nil},
		{"nbf_skew_exact_reject", nil, func(c map[string]any) { c["nbf"] = now.Unix() + 31 }, ErrIAPInvalidToken},
		{"email_nbsp_rejected", nil, func(c map[string]any) { c["email"] = "admin@example.test\u00a0" }, ErrIAPInvalidToken},
		{"email_tab_rejected", nil, func(c map[string]any) { c["email"] = "admin@example.test\t" }, ErrIAPInvalidToken},
		{"wrong_audience", nil, func(c map[string]any) { c["aud"] = "/projects/999/apps/other" }, ErrIAPInvalidAudience},
	}
	for _, tc := range cases {
		claims := baseClaims()
		if tc.mutate != nil {
			tc.mutate(claims)
		}
		_, err := v.VerifyToken(context.Background(), makeTok(tc.header, claims), now)
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: got err=%v, want %v", tc.name, err, tc.wantErr)
		}
	}
}

func TestAuthHardenR278OAuthCallbackExpiresInNonceAndDisconnect(t *testing.T) {
	now := time.Unix(1800001000, 0).UTC()
	var revoked atomic.Int32
	var lastRevoked atomic.Value

	var tokenHandler func() *http.Response
	var userInfoEmail string

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r278",
		ClientSecret: "secret-r278",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		AuthURL:      "https://auth.invalid/v2/auth",
		TokenURL:     "https://token.invalid/token",
		UserInfoURL:  "https://userinfo.invalid/me",
		RevokeURL:    "https://revoke.invalid/revoke",
		CookieKey:    []byte("r278-oauth-cookie-master-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }
	oauth.httpClient = &http.Client{Transport: r278RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "token.invalid":
			return tokenHandler(), nil
		case "userinfo.invalid":
			return r278JSONResponse(http.StatusOK, fmt.Sprintf(`{"email":%q,"email_verified":true}`, userInfoEmail)), nil
		case "revoke.invalid":
			body, _ := io.ReadAll(r.Body)
			vals, _ := url.ParseQuery(string(body))
			lastRevoked.Store(vals.Get("token"))
			revoked.Add(1)
			return r278JSONResponse(http.StatusOK, `{}`), nil
		default:
			return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
		}
	})}

	sealState := func(st oauthStatePayload) *http.Cookie {
		t.Helper()
		sealed, err := oauth.sealJSONWithAAD(st, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		return &http.Cookie{Name: oauthStateCookieName, Value: sealed}
	}

	assertStateCleared := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName && c.MaxAge == -1 {
				return
			}
		}
		t.Errorf("expected state cookie cleared with MaxAge=-1")
	}

	// expires_in boundary clamping: 60->3600, 61->61, 86400->86400, 86401->86400.
	userInfoEmail = "user@example.test"
	for _, tc := range []struct {
		expiresIn  int
		wantMaxAge int
		tokenType  string
	}{
		{60, 3600, "bearer"},
		{61, 61, ""},
		{86400, 86400, "Bearer"},
		{86401, 86400, "BEARER"},
	} {
		tokenHandler = func() *http.Response {
			return r278JSONResponse(http.StatusOK, fmt.Sprintf(`{"access_token":"tok-r278-%d","expires_in":%d,"token_type":%q}`, tc.expiresIn, tc.expiresIn, tc.tokenType))
		}
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st1&code=code1", nil)
		req.AddCookie(sealState(oauthStatePayload{
			State:        "st1",
			Nonce:        "n1",
			CodeVerifier: "verifier-1",
			ReturnTo:     "/host",
			ExpiresAt:    now.Unix() + 300,
		}))
		rec := httptest.NewRecorder()
		oauth.HandleCallback(nil)(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/host?oauth=connected" {
			t.Fatalf("expires_in=%d: unexpected redirect %d %q", tc.expiresIn, rec.Code, rec.Header().Get("Location"))
		}
		assertStateCleared(t, rec)
		var gotMaxAge int
		for _, c := range rec.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				gotMaxAge = c.MaxAge
			}
		}
		if gotMaxAge != tc.wantMaxAge {
			t.Errorf("expires_in=%d: got cookie MaxAge=%d, want %d", tc.expiresIn, gotMaxAge, tc.wantMaxAge)
		}
	}

	// Duplicate state, duplicate code, oversized code, and error sanitization.
	queryCases := []struct {
		name     string
		query    string
		wantDest string
	}{
		{"dup_state", "state=st1&state=st2&code=c1", "/?oauth_error=state_mismatch"},
		{"dup_code", "state=st1&code=c1&code=c2", "/?oauth_error=invalid_code"},
		{"oversize_code", "state=st1&code=" + strings.Repeat("a", maxOAuthCodeLen+1), "/?oauth_error=invalid_code"},
		{"missing_code", "state=st1", "/?oauth_error=missing_code"},
		{"valid_error", "state=st1&error=access_denied", "/?oauth_error=access_denied"},
		{"sanitized_error", "state=st1&error=" + url.QueryEscape("bad<script>"), "/?oauth_error=oauth_error"},
	}
	for _, tc := range queryCases {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?"+tc.query, nil)
		req.AddCookie(sealState(oauthStatePayload{
			State:        "st1",
			CodeVerifier: "v1",
			ReturnTo:     "/",
			ExpiresAt:    now.Unix() + 300,
		}))
		rec := httptest.NewRecorder()
		oauth.HandleCallback(nil)(rec, req)
		if rec.Header().Get("Location") != tc.wantDest {
			t.Errorf("%s: got Location=%q, want %q", tc.name, rec.Header().Get("Location"), tc.wantDest)
		}
		assertStateCleared(t, rec)
	}

	// Non-Bearer token_type and oversized id_token fail token exchange.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"basic_token_type", `{"access_token":"tok-basic","expires_in":3600,"token_type":"Basic"}`},
		{"oversize_id_token", fmt.Sprintf(`{"access_token":"tok-big","expires_in":3600,"id_token":%q}`, strings.Repeat("x", maxOAuthIDTokenLen+1))},
		{"zwsp_access_token", `{"access_token":"tok\u200bbad","expires_in":3600}`},
	} {
		tokenHandler = func() *http.Response { return r278JSONResponse(http.StatusOK, tc.body) }
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st1&code=c1", nil)
		req.AddCookie(sealState(oauthStatePayload{State: "st1", CodeVerifier: "v1", ReturnTo: "/", ExpiresAt: now.Unix() + 300}))
		rec := httptest.NewRecorder()
		oauth.HandleCallback(nil)(rec, req)
		if rec.Header().Get("Location") != "/?oauth_error=token_exchange_failed" {
			t.Errorf("%s: got Location=%q", tc.name, rec.Header().Get("Location"))
		}
	}

	// ID token nonce mismatch, duplicate JSON key, and non-canonical casing trigger revoke + nonce_mismatch.
	for _, tc := range []struct {
		name    string
		idToken string
	}{
		{"mismatch", r278FakeIDToken(t, `{"nonce":"wrong"}`)},
		{"dup_key", r278FakeIDToken(t, `{"nonce":"n1","nonce":"n2"}`)},
		{"non_canonical", r278FakeIDToken(t, `{"Nonce":"n1"}`)},
		{"bad_parts", "only.two"},
	} {
		before := revoked.Load()
		tokenHandler = func() *http.Response {
			return r278JSONResponse(http.StatusOK, fmt.Sprintf(`{"access_token":"tok-revoke-%s","expires_in":3600,"id_token":%q}`, tc.name, tc.idToken))
		}
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st1&code=c1", nil)
		req.AddCookie(sealState(oauthStatePayload{State: "st1", Nonce: "n1", CodeVerifier: "v1", ReturnTo: "/", ExpiresAt: now.Unix() + 300}))
		rec := httptest.NewRecorder()
		oauth.HandleCallback(nil)(rec, req)
		if rec.Header().Get("Location") != "/?oauth_error=nonce_mismatch" {
			t.Errorf("%s: got Location=%q, want nonce_mismatch", tc.name, rec.Header().Get("Location"))
		}
		if revoked.Load() != before+1 {
			t.Errorf("%s: expected best-effort revoke call", tc.name)
		}
	}

	// IAP-required callback checks expected email & allowlist fallback.
	priv := r278NewECKey(t)
	iap := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/1/apps/r278",
		AdminEmails: ParseAdminEmails("admin@example.test,delegate@example.test"),
	})
	iap.now = func() time.Time { return now }
	iap.keys["k1"] = &priv.PublicKey
	iap.fetchedAt = now
	iapJWT := r278SignJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k1"}, map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/r278", "sub": "s1",
		"email": "admin@example.test", "iat": now.Unix() - 10, "exp": now.Unix() + 300,
	})
	tokenHandler = func() *http.Response {
		return r278JSONResponse(http.StatusOK, `{"access_token":"tok-iap-cb","expires_in":3600}`)
	}

	// Non-allowlisted userinfo email differs from IAP identity -> revoke + unauthorized_email.
	userInfoEmail = "outsider@example.test"
	before := revoked.Load()
	reqDeny := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st1&code=c1", nil)
	reqDeny.Header.Set(IAPAssertionHeader, iapJWT)
	reqDeny.AddCookie(sealState(oauthStatePayload{State: "st1", ExpectedEmail: "admin@example.test", CodeVerifier: "v1", ReturnTo: "/", ExpiresAt: now.Unix() + 300}))
	recDeny := httptest.NewRecorder()
	oauth.HandleCallback(iap)(recDeny, reqDeny)
	if recDeny.Header().Get("Location") != "/?oauth_error=unauthorized_email" || revoked.Load() != before+1 {
		t.Fatalf("expected unauthorized_email + revoke, got loc=%q revoked=%d", recDeny.Header().Get("Location"), revoked.Load()-before)
	}

	// Allowlisted alternate email succeeds.
	userInfoEmail = "delegate@example.test"
	reqAllow := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st1&code=c1", nil)
	reqAllow.Header.Set(IAPAssertionHeader, iapJWT)
	reqAllow.AddCookie(sealState(oauthStatePayload{State: "st1", ExpectedEmail: "admin@example.test", CodeVerifier: "v1", ReturnTo: "/", ExpiresAt: now.Unix() + 300}))
	recAllow := httptest.NewRecorder()
	oauth.HandleCallback(iap)(recAllow, reqAllow)
	if recAllow.Header().Get("Location") != "/?oauth=connected" {
		t.Fatalf("expected allowlisted delegate email accepted, got %q", recAllow.Header().Get("Location"))
	}

	// HandleDisconnect revokes valid token even if request context is already canceled.
	sealedSess, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "user@example.test",
		AccessToken: "tok-disconnect-ctx",
		ExpiresAt:   now.Unix() - 10, // even expired token is revoked on disconnect
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("seal session: %v", err)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	before = revoked.Load()
	reqDisc := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/oauth/google/disconnect", nil).WithContext(canceledCtx)
	reqDisc.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedSess})
	recDisc := httptest.NewRecorder()
	oauth.HandleDisconnect()(recDisc, reqDisc)
	if recDisc.Code != http.StatusOK || revoked.Load() != before+1 || lastRevoked.Load() != "tok-disconnect-ctx" {
		t.Fatalf("expected revoke despite canceled ctx: code=%d revoked=%d last=%v", recDisc.Code, revoked.Load()-before, lastRevoked.Load())
	}

	// Corrupt cookie clears session without revoking.
	before = revoked.Load()
	reqCorrupt := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/oauth/google/disconnect", nil)
	reqCorrupt.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: "not-valid-cipher"})
	recCorrupt := httptest.NewRecorder()
	oauth.HandleDisconnect()(recCorrupt, reqCorrupt)
	if recCorrupt.Code != http.StatusOK || revoked.Load() != before {
		t.Fatalf("corrupt cookie should not call revoke: code=%d delta=%d", recCorrupt.Code, revoked.Load()-before)
	}

	// sanitizeHostHeader edge cases.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"quiz.example.test, evil.example.test", "quiz.example.test"},
		{"quiz.example.test:", ""},
		{"quiz.example.test:0", ""},
		{"quiz.example.test:65536", ""},
		{"quiz.example.test:0443", ""},
		{"quiz.example.test:8443", "quiz.example.test:8443"},
		{"user@quiz.example.test", ""},
		{"quiz.example.test;x=1", ""},
		{`quiz.example.test\path`, ""},
	} {
		if got := sanitizeHostHeader(tc.in); got != tc.want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAuthHardenR278SessionSignerAndProxyTrustEdges(t *testing.T) {
	now := time.Unix(1800002000, 0).UTC()
	signer, err := NewSigner("r278-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }

	// ttl <= 0 falls back to DefaultSessionTTL; positive TTL honored.
	hDef := signer.SignHostWithTTL("ab23cd", 0)
	if role, _, ok := signer.VerifyAt(hDef, "ab23cd", now.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost {
		t.Fatalf("expected default TTL valid 1s before expiry, got ok=%v role=%q", ok, role)
	}
	if _, _, ok := signer.VerifyAt(hDef, "ab23cd", now.Add(DefaultSessionTTL)); ok {
		t.Fatal("expected default TTL rejected at exact expiry")
	}

	pShort := signer.SignPlayerWithTTL("ab23cd", "p-1", 10*time.Second)
	if role, pid, ok := signer.VerifyAt(pShort, "AB23CD", now.Add(9*time.Second)); !ok || role != RolePlayer || pid != "p-1" {
		t.Fatalf("expected player token valid 1s before expiry, got ok=%v role=%q pid=%q", ok, role, pid)
	}
	if _, _, ok := signer.VerifyAt(pShort, "AB23CD", now.Add(10*time.Second)); ok {
		t.Fatal("expected player token rejected at exact expiry")
	}

	// Leading-zero exp and uppercase MAC rejected.
	parts := strings.Split(hDef, "|")
	parts[2] = "0" + parts[2]
	if _, _, ok := signer.VerifyAt(strings.Join(parts, "|"), "AB23CD", now); ok {
		t.Fatal("expected leading-zero exp rejected")
	}
	upperParts := strings.Split(hDef, "|")
	upperParts[3] = strings.ToUpper(upperParts[3])
	if _, _, ok := signer.VerifyAt(strings.Join(upperParts, "|"), "AB23CD", now); ok {
		t.Fatal("expected uppercase hex MAC rejected")
	}

	// Zero-value and nil Signer fail closed.
	var nilSigner *Signer
	zeroSigner := &Signer{}
	for _, s := range []*Signer{nilSigner, zeroSigner} {
		if s.SignHost("AB23CD") != "" || s.SignPlayer("AB23CD", "p1") != "" || s.KeyMaterial() != nil {
			t.Fatal("expected nil/zero signer to return empty tokens and nil key material")
		}
		if _, _, ok := s.Verify(hDef, "AB23CD"); ok {
			t.Fatal("expected nil/zero signer Verify to return false")
		}
	}

	// SetHostCookie / SetPlayerCookie nil writer no-op and HTTPS flags.
	SetHostCookie(nil, nil, "tok")
	SetPlayerCookie(nil, nil, "tok")
	rec := httptest.NewRecorder()
	tlsReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
	tlsReq.RemoteAddr = "203.0.113.9:1234"
	tlsReq.TLS = &tls.ConnectionState{}
	SetHostCookie(rec, tlsReq, "htok")
	SetPlayerCookie(rec, tlsReq, "ptok")
	if len(rec.Result().Cookies()) != 2 {
		t.Fatalf("expected 2 cookies set, got %d", len(rec.Result().Cookies()))
	}
	for _, c := range rec.Result().Cookies() {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("cookie %s unexpected flags: %+v", c.Name, c)
		}
	}

	// IsHTTPS comma-separated X-Forwarded-Proto & proxy trust.
	reqTrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil)
	reqTrusted.RemoteAddr = "100.64.0.5:8080"
	reqTrusted.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(reqTrusted) {
		t.Fatal("expected trusted CGNAT hop with first proto https to be HTTPS")
	}
	reqTrustedHTTP := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil)
	reqTrustedHTTP.RemoteAddr = "100.64.0.5:8080"
	reqTrustedHTTP.Header.Set("X-Forwarded-Proto", "http, https")
	if IsHTTPS(reqTrustedHTTP) {
		t.Fatal("expected first proto http not to be HTTPS")
	}
	reqUntrusted := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.5:8080"
	reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if IsHTTPS(reqUntrusted) {
		t.Fatal("expected untrusted remote addr X-Forwarded-Proto ignored")
	}

	// NewGoogleOAuth defaults empty URLs.
	defOAuth, err := NewGoogleOAuth(GoogleOAuthConfig{CookieKey: []byte("r278-key")})
	if err != nil {
		t.Fatalf("NewGoogleOAuth defaults: %v", err)
	}
	if defOAuth.cfg.AuthURL != DefaultGoogleAuthURL || defOAuth.cfg.TokenURL != DefaultGoogleTokenURL ||
		defOAuth.cfg.UserInfoURL != DefaultGoogleUserURL || defOAuth.cfg.RevokeURL != DefaultGoogleRevokeURL ||
		defOAuth.cfg.CookieKey != nil {
		t.Fatalf("unexpected defaults: %+v", defOAuth.cfg)
	}

	// DeriveSubkey determinism and domain separation across all labels.
	master := []byte("r278-master")
	labels := []string{subkeyLabelSessionHMAC, subkeyLabelProxyHMAC, subkeyLabelOAuthAESGCM, subkeyLabelKeyMaterial}
	seen := make(map[string]string, len(labels))
	for _, lbl := range labels {
		k1 := DeriveSubkey(master, lbl)
		k2 := DeriveSubkey(master, lbl)
		if len(k1) != 32 || !bytes.Equal(k1, k2) {
			t.Fatalf("DeriveSubkey(%q) not deterministic 32 bytes", lbl)
		}
		if prev, dup := seen[string(k1)]; dup {
			t.Fatalf("DeriveSubkey collision between %q and %q", prev, lbl)
		}
		seen[string(k1)] = lbl
	}
}

func TestAuthHardenR278ConcurrentIAPSessionAndOAuthRace(t *testing.T) {
	now := time.Unix(1800003000, 0).UTC()
	priv := r278NewECKey(t)
	jwkBody, _ := json.Marshal(map[string]any{"keys": []any{r278JWKEntry("k-race", "sig", "ES256", &priv.PublicKey)}})
	proxySecret := []byte("r278-race-proxy-secret")

	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/race",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            "https://jwk.invalid/race",
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278JSONResponse(http.StatusOK, string(jwkBody)), nil
	})}
	jwt := r278SignJWT(t, priv, map[string]any{"alg": "ES256", "kid": "k-race"}, map[string]any{
		"iss": iapIssuer, "aud": "/projects/1/apps/race", "sub": "sub-race",
		"email": "admin@example.test", "iat": now.Unix() - 5, "exp": now.Unix() + 600,
	})
	proxySig := SignProxyAssertion(proxySecret, jwt, now)

	signer, err := NewSigner("r278-race-session")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		AuthURL:      "https://auth.invalid/v2/auth",
		RevokeURL:    "https://revoke.invalid/revoke",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }
	oauth.httpClient = &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278JSONResponse(http.StatusOK, `{}`), nil
	})}
	sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "admin@example.test",
		AccessToken: "tok-race",
		ExpiresAt:   now.Unix() + 600,
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				room := fmt.Sprintf("RM%02d%02d", id, i%10)
				htok := signer.SignHost(room)
				if role, _, ok := signer.VerifyAt(htok, room, now); !ok || role != RoleHost {
					t.Errorf("verify host failed: %v %q", ok, role)
				}
				ptok := signer.SignPlayer(room, fmt.Sprintf("p-%d", id))
				if role, _, ok := signer.VerifyAt(ptok, room, now); !ok || role != RolePlayer {
					t.Errorf("verify player failed: %v %q", ok, role)
				}

				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/admin", nil)
				if i%2 == 0 {
					req.Header.Set(IAPAssertionHeader, jwt)
				} else {
					req.Header.Set(ProxyIAPAssertionHeader, jwt)
					req.Header.Set(ProxyAuthHeader, proxySig)
				}
				if _, err := v.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("VerifyRequest failed: %v", err)
				}

				readReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
				readReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if sess, ok := oauth.ReadSession(readReq); !ok || sess.Email != "admin@example.test" {
					t.Errorf("ReadSession failed: %v %+v", ok, sess)
				}

				_ = DeriveSubkey(signer.KeyMaterial(), subkeyLabelProxyHMAC)
			}
		}(g)
	}
	wg.Wait()
}
