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

type r3AuthRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r3AuthRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func r3AuthJSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func r3AuthMustES256Key(tb testing.TB) *ecdsa.PrivateKey {
	tb.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatalf("generate P-256 key: %v", err)
	}
	return priv
}

func r3AuthSignJWT(tb testing.TB, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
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
	digest := sha256.Sum256([]byte(input))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		tb.Fatalf("sign ES256: %v", err)
	}
	sig := make([]byte, 64)
	rInt.FillBytes(sig[:32])
	sInt.FillBytes(sig[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r3AuthUnsignedIDToken(tb testing.TB, nonce string) string {
	tb.Helper()
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`))
	payloadBytes, err := json.Marshal(map[string]any{"nonce": nonce})
	if err != nil {
		tb.Fatalf("marshal id_token payload: %v", err)
	}
	return hdr + "." + base64.RawURLEncoding.EncodeToString(payloadBytes) + ".sig"
}

func r3AuthJWKSetJSON(tb testing.TB, entries map[string]*ecdsa.PublicKey) string {
	tb.Helper()
	type jwk struct {
		Kid string `json:"kid"`
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		Use string `json:"use"`
		Alg string `json:"alg"`
		X   string `json:"x"`
		Y   string `json:"y"`
	}
	keys := make([]jwk, 0, len(entries))
	for kid, pub := range entries {
		xBuf := make([]byte, 32)
		yBuf := make([]byte, 32)
		pub.X.FillBytes(xBuf)
		pub.Y.FillBytes(yBuf)
		keys = append(keys, jwk{
			Kid: kid,
			Kty: "EC",
			Crv: "P-256",
			Use: "sig",
			Alg: "ES256",
			X:   base64.RawURLEncoding.EncodeToString(xBuf),
			Y:   base64.RawURLEncoding.EncodeToString(yBuf),
		})
	}
	raw, err := json.Marshal(map[string]any{"keys": keys})
	if err != nil {
		tb.Fatalf("marshal JWKS: %v", err)
	}
	return string(raw)
}

func r3AuthNewFakeOAuth(t *testing.T, clock *atomic.Int64, rt http.RoundTripper) *GoogleOAuth {
	t.Helper()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-id.example.test",
		ClientSecret: "client-secret-placeholder",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		AuthURL:      "https://accounts.example.test/o/oauth2/v2/auth",
		TokenURL:     "https://oauth2.example.test/token",
		UserInfoURL:  "https://openidconnect.example.test/v1/userinfo",
		RevokeURL:    "https://oauth2.example.test/revoke",
		CookieKey:    []byte("r3-oauth-deterministic-test-key!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	if rt != nil {
		g.httpClient = &http.Client{
			Transport: rt,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return g
}

func r3AuthFindCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func r3AuthAssertStateCookieCleared(t *testing.T, resp *http.Response, wantSecure bool) {
	t.Helper()
	c := r3AuthFindCookie(resp, oauthStateCookieName)
	if c == nil {
		t.Fatalf("expected %s cookie to be cleared", oauthStateCookieName)
	}
	if c.Value != "" || c.MaxAge != -1 || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != wantSecure || c.Path != "/" {
		t.Fatalf("cleared state cookie = %+v, want empty MaxAge=-1 HttpOnly=true SameSite=Lax Secure=%v Path=/", c, wantSecure)
	}
}

func TestR3OAuthHandleStartPKCEAndConfigEdges(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(base.UnixNano())

	t.Run("invalid_auth_url_returns_500", func(t *testing.T) {
		for _, badURL := range []string{"javascript:alert(1)", "https:///no-host", "ftp://accounts.example.test/auth", "://bad"} {
			g := r3AuthNewFakeOAuth(t, &clock, nil)
			g.cfg.AuthURL = badURL
			req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
			req.Header.Set("X-Forwarded-Proto", "https")
			rec := httptest.NewRecorder()
			g.HandleStart(nil)(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Errorf("AuthURL=%q status=%d, want 500", badURL, rec.Code)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("AuthURL=%q missing Cache-Control: no-store", badURL)
			}
		}
	})

	t.Run("pkce_s256_matches_sealed_state_and_return_to_sanitized", func(t *testing.T) {
		cases := []struct {
			rawReturn  string
			wantReturn string
		}{
			{"", "/"},
			{"/host", "/host"},
			{"  /host  ", "/host"},
			{"/host/extra", "/"},
			{"https://evil.example.test/host", "/"},
			{"//evil.example.test", "/"},
		}
		for _, tc := range cases {
			g := r3AuthNewFakeOAuth(t, &clock, nil)
			target := "https://quiz.example.test/api/oauth/google/start"
			if tc.rawReturn != "" {
				target += "?return_to=" + url.QueryEscape(tc.rawReturn)
			}
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.RemoteAddr = "127.0.0.1:4321"
			req.Header.Set("X-Forwarded-Proto", "https")
			rec := httptest.NewRecorder()
			g.HandleStart(nil)(rec, req)

			res := rec.Result()
			if res.StatusCode != http.StatusFound {
				t.Fatalf("return_to=%q status=%d, want 302", tc.rawReturn, res.StatusCode)
			}
			stateCookie := r3AuthFindCookie(res, oauthStateCookieName)
			if stateCookie == nil || !stateCookie.Secure || !stateCookie.HttpOnly || stateCookie.MaxAge != int(oauthStateTTL.Seconds()) {
				t.Fatalf("return_to=%q unexpected state cookie: %+v", tc.rawReturn, stateCookie)
			}
			var saved oauthStatePayload
			if err := g.openJSONWithAAD(stateCookie.Value, &saved, oauthAADState); err != nil {
				t.Fatalf("open sealed state: %v", err)
			}
			if saved.ReturnTo != tc.wantReturn {
				t.Errorf("return_to=%q saved.ReturnTo=%q, want %q", tc.rawReturn, saved.ReturnTo, tc.wantReturn)
			}
			if saved.ExpiresAt != base.Add(oauthStateTTL).Unix() {
				t.Errorf("saved.ExpiresAt=%d, want %d", saved.ExpiresAt, base.Add(oauthStateTTL).Unix())
			}

			loc, err := url.Parse(res.Header.Get("Location"))
			if err != nil {
				t.Fatalf("parse Location: %v", err)
			}
			q := loc.Query()
			if q.Get("state") != saved.State || q.Get("nonce") != saved.Nonce {
				t.Errorf("query state/nonce mismatch against sealed state")
			}
			if q.Get("prompt") != "select_account" || q.Get("login_hint") != "" {
				t.Errorf("without IAP want prompt=select_account and empty login_hint, got prompt=%q login_hint=%q", q.Get("prompt"), q.Get("login_hint"))
			}
			sum := sha256.Sum256([]byte(saved.CodeVerifier))
			wantChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if q.Get("code_challenge") != wantChallenge || q.Get("code_challenge_method") != "S256" {
				t.Errorf("PKCE challenge mismatch: got %q (%q), want %q (S256)", q.Get("code_challenge"), q.Get("code_challenge_method"), wantChallenge)
			}
		}
	})

	t.Run("with_iap_sets_login_hint_and_omits_prompt", func(t *testing.T) {
		priv := r3AuthMustES256Key(t)
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: ParseAdminEmails("host@example.test"),
		})
		v.now = func() time.Time { return base }
		v.keys["kid-1"] = &priv.PublicKey
		v.fetchedAt = base

		tok := r3AuthSignJWT(t, priv,
			map[string]any{"alg": "ES256", "kid": "kid-1"},
			map[string]any{
				"iss":   iapIssuer,
				"aud":   "/projects/1/apps/quiz",
				"sub":   "sub-host",
				"email": "HOST@example.test",
				"iat":   base.Unix(),
				"exp":   base.Add(time.Minute).Unix(),
			},
		)

		g := r3AuthNewFakeOAuth(t, &clock, nil)
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start?return_to=/host", nil)
		req.Header.Set(IAPAssertionHeader, tok)
		rec := httptest.NewRecorder()
		g.HandleStart(v)(rec, req)

		res := rec.Result()
		if res.StatusCode != http.StatusFound {
			t.Fatalf("status=%d, want 302", res.StatusCode)
		}
		loc, _ := url.Parse(res.Header.Get("Location"))
		q := loc.Query()
		if q.Get("login_hint") != "host@example.test" || q.Get("prompt") != "" {
			t.Fatalf("with IAP got login_hint=%q prompt=%q, want host@example.test and empty prompt", q.Get("login_hint"), q.Get("prompt"))
		}
		var saved oauthStatePayload
		if err := g.openJSONWithAAD(r3AuthFindCookie(res, oauthStateCookieName).Value, &saved, oauthAADState); err != nil {
			t.Fatalf("open state: %v", err)
		}
		if saved.ExpectedEmail != "host@example.test" {
			t.Fatalf("saved.ExpectedEmail=%q, want host@example.test", saved.ExpectedEmail)
		}
	})
}

func TestR3OAuthHandleCallbackTTLNonceIAPAndCookieClearing(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(base.UnixNano())

	t.Run("ttl_clamping_boundaries_and_optional_nonce", func(t *testing.T) {
		cases := []struct {
			name        string
			expiresIn   int
			stateNonce  string
			idToken     string
			wantMaxAge  int
			wantErrCode string
		}{
			{"neg_ttl_defaults_3600", -10, "n1", r3AuthUnsignedIDToken(t, "n1"), 3600, ""},
			{"boundary_60_defaults_3600", 60, "n1", r3AuthUnsignedIDToken(t, "n1"), 3600, ""},
			{"boundary_61_kept", 61, "n1", r3AuthUnsignedIDToken(t, "n1"), 61, ""},
			{"max_ttl_exact", maxOAuthSessionTTL, "n1", r3AuthUnsignedIDToken(t, "n1"), maxOAuthSessionTTL, ""},
			{"above_max_ttl_clamped", maxOAuthSessionTTL + 1, "n1", r3AuthUnsignedIDToken(t, "n1"), maxOAuthSessionTTL, ""},
			{"empty_state_nonce_skips_check", 120, "", r3AuthUnsignedIDToken(t, "other"), 120, ""},
			{"empty_id_token_skips_check", 120, "n1", "", 120, ""},
			{"nonce_mismatch_revokes_and_fails", 120, "expected-nonce", r3AuthUnsignedIDToken(t, "wrong-nonce"), 0, "nonce_mismatch"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var revoked atomic.Int32
				var revokedTok atomic.Value
				rt := r3AuthRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.String() {
					case "https://oauth2.example.test/token":
						raw, _ := json.Marshal(map[string]any{
							"access_token": "tok-" + tc.name,
							"expires_in":   tc.expiresIn,
							"token_type":   "bearer",
							"id_token":     tc.idToken,
						})
						return r3AuthJSONResp(http.StatusOK, string(raw)), nil
					case "https://openidconnect.example.test/v1/userinfo":
						return r3AuthJSONResp(http.StatusOK, `{"email":"USER@EXAMPLE.TEST","email_verified":true}`), nil
					case "https://oauth2.example.test/revoke":
						body, _ := io.ReadAll(req.Body)
						vals, _ := url.ParseQuery(string(body))
						revokedTok.Store(vals.Get("token"))
						revoked.Add(1)
						return r3AuthJSONResp(http.StatusOK, "{}"), nil
					default:
						return r3AuthJSONResp(http.StatusNotFound, "{}"), nil
					}
				})
				g := r3AuthNewFakeOAuth(t, &clock, rt)
				sealed, err := g.sealJSONWithAAD(oauthStatePayload{
					State:        "state-ok",
					Nonce:        tc.stateNonce,
					CodeVerifier: "verifier-ok",
					ReturnTo:     "/host",
					ExpiresAt:    base.Add(time.Minute).Unix(),
				}, oauthAADState)
				if err != nil {
					t.Fatalf("seal state: %v", err)
				}
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=state-ok&code=auth-code", nil)
				req.RemoteAddr = "10.0.0.5:8080"
				req.Header.Set("X-Forwarded-Proto", "https")
				req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealed})
				rec := httptest.NewRecorder()
				g.HandleCallback(nil)(rec, req)

				res := rec.Result()
				r3AuthAssertStateCookieCleared(t, res, true)
				if res.StatusCode != http.StatusFound {
					t.Fatalf("status=%d, want 302", res.StatusCode)
				}
				loc := res.Header.Get("Location")
				if tc.wantErrCode != "" {
					want := "/host?oauth_error=" + tc.wantErrCode
					if loc != want {
						t.Fatalf("Location=%q, want %q", loc, want)
					}
					if revoked.Load() != 1 || revokedTok.Load() != "tok-"+tc.name {
						t.Fatalf("expected revoke of tok-%s once, got count=%d tok=%v", tc.name, revoked.Load(), revokedTok.Load())
					}
					return
				}
				if loc != "/host?oauth=connected" {
					t.Fatalf("Location=%q, want /host?oauth=connected", loc)
				}
				sessCookie := r3AuthFindCookie(res, GoogleOAuthCookieName)
				if sessCookie == nil || sessCookie.MaxAge != tc.wantMaxAge {
					t.Fatalf("session cookie MaxAge=%v, want %d", sessCookie, tc.wantMaxAge)
				}
				if revoked.Load() != 0 {
					t.Fatalf("unexpected revoke count=%d", revoked.Load())
				}
				verifyReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
				verifyReq.AddCookie(sessCookie)
				sess, ok := g.ReadSession(verifyReq)
				if !ok || sess.Email != "user@example.test" || sess.ExpiresAt != base.Add(time.Duration(tc.wantMaxAge)*time.Second).Unix() {
					t.Fatalf("ReadSession = (%+v, %v), want email=user@example.test exp=%d", sess, ok, base.Add(time.Duration(tc.wantMaxAge)*time.Second).Unix())
				}
			})
		}
	})

	t.Run("callback_clears_state_cookie_and_sanitizes_error_param", func(t *testing.T) {
		g := r3AuthNewFakeOAuth(t, &clock, nil)
		sealed, err := g.sealJSONWithAAD(oauthStatePayload{
			State:        "st-1",
			CodeVerifier: "ver-1",
			ReturnTo:     "/host",
			ExpiresAt:    base.Add(time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		badCases := []struct {
			name    string
			query   string
			cookie  string
			wantLoc string
		}{
			{"missing_state_cookie", "?state=st-1&code=c", "", "/?oauth_error=missing_state"},
			{"duplicate_state", "?state=st-1&state=st-1&code=c", sealed, "/host?oauth_error=state_mismatch"},
			{"duplicate_code", "?state=st-1&code=a&code=b", sealed, "/host?oauth_error=invalid_code"},
			{"missing_code", "?state=st-1", sealed, "/host?oauth_error=missing_code"},
			{"oversized_code", "?state=st-1&code=" + strings.Repeat("a", maxOAuthCodeLen+1), sealed, "/host?oauth_error=invalid_code"},
			{"valid_error_param", "?state=st-1&error=access_denied.v1-test", sealed, "/host?oauth_error=access_denied.v1-test"},
			{"unsafe_error_param", "?state=st-1&error=" + url.QueryEscape("bad<script>"), sealed, "/host?oauth_error=oauth_error"},
			{"too_long_error_param", "?state=st-1&error=" + strings.Repeat("x", 65), sealed, "/host?oauth_error=oauth_error"},
			{"wrong_aad_state_cookie", "?state=st-1&code=c", "", "/?oauth_error=missing_state"},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "http://quiz.example.test/api/oauth/google/callback"+tc.query, nil)
				req.RemoteAddr = "127.0.0.1:1234"
				if tc.cookie != "" {
					req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: tc.cookie})
				}
				rec := httptest.NewRecorder()
				g.HandleCallback(nil)(rec, req)
				res := rec.Result()
				r3AuthAssertStateCookieCleared(t, res, false)
				if got := res.Header.Get("Location"); got != tc.wantLoc {
					t.Fatalf("Location=%q, want %q", got, tc.wantLoc)
				}
			})
		}
	})

	t.Run("callback_iap_email_binding_and_allowlist", func(t *testing.T) {
		priv := r3AuthMustES256Key(t)
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: ParseAdminEmails("host@example.test, alt-admin@example.test"),
		})
		v.now = func() time.Time { return base }
		v.keys["kid-1"] = &priv.PublicKey
		v.fetchedAt = base

		iapTok := r3AuthSignJWT(t, priv,
			map[string]any{"alg": "ES256", "kid": "kid-1"},
			map[string]any{
				"iss":   iapIssuer,
				"aud":   "/projects/1/apps/quiz",
				"sub":   "sub-host",
				"email": "host@example.test",
				"iat":   base.Unix(),
				"exp":   base.Add(time.Minute).Unix(),
			},
		)

		cases := []struct {
			name          string
			expectedEmail string
			userinfoEmail string
			wantLoc       string
			wantExchange  int32
			wantRevoke    int32
		}{
			{"empty_expected_blocks_before_exchange", "", "host@example.test", "/host?oauth_error=unauthorized_email", 0, 0},
			{"mismatched_expected_blocks_before_exchange", "other@example.test", "host@example.test", "/host?oauth_error=unauthorized_email", 0, 0},
			{"case_fold_match_and_alt_admin_allowed", "HOST@EXAMPLE.TEST", "alt-admin@example.test", "/host?oauth=connected", 1, 0},
			{"userinfo_non_admin_revokes", "host@example.test", "intruder@example.test", "/host?oauth_error=unauthorized_email", 1, 1},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var exchanges, revokes atomic.Int32
				rt := r3AuthRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					switch req.URL.String() {
					case "https://oauth2.example.test/token":
						exchanges.Add(1)
						return r3AuthJSONResp(http.StatusOK, `{"access_token":"tok-iap","expires_in":300,"token_type":"Bearer"}`), nil
					case "https://openidconnect.example.test/v1/userinfo":
						return r3AuthJSONResp(http.StatusOK, `{"email":"`+tc.userinfoEmail+`","email_verified":true}`), nil
					case "https://oauth2.example.test/revoke":
						revokes.Add(1)
						return r3AuthJSONResp(http.StatusOK, "{}"), nil
					default:
						return r3AuthJSONResp(http.StatusNotFound, "{}"), nil
					}
				})
				g := r3AuthNewFakeOAuth(t, &clock, rt)
				sealed, err := g.sealJSONWithAAD(oauthStatePayload{
					State:         "st-iap",
					CodeVerifier:  "ver-iap",
					ExpectedEmail: tc.expectedEmail,
					ReturnTo:      "/host",
					ExpiresAt:     base.Add(time.Minute).Unix(),
				}, oauthAADState)
				if err != nil {
					t.Fatalf("seal state: %v", err)
				}
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state=st-iap&code=ok", nil)
				req.Header.Set(IAPAssertionHeader, iapTok)
				req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealed})
				rec := httptest.NewRecorder()
				g.HandleCallback(v)(rec, req)
				if got := rec.Result().Header.Get("Location"); got != tc.wantLoc {
					t.Fatalf("Location=%q, want %q", got, tc.wantLoc)
				}
				if exchanges.Load() != tc.wantExchange || revokes.Load() != tc.wantRevoke {
					t.Fatalf("exchanges=%d revokes=%d, want %d/%d", exchanges.Load(), revokes.Load(), tc.wantExchange, tc.wantRevoke)
				}
			})
		}
	})
}

func TestR3OAuthSessionBoundsDisconnectAndHelpers(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(base.UnixNano())

	var revokeCount atomic.Int32
	var lastRevoked atomic.Value
	rt := r3AuthRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://oauth2.example.test/revoke":
			body, _ := io.ReadAll(req.Body)
			vals, _ := url.ParseQuery(string(body))
			lastRevoked.Store(vals.Get("token"))
			revokeCount.Add(1)
			return r3AuthJSONResp(http.StatusOK, "{}"), nil
		default:
			return r3AuthJSONResp(http.StatusNotFound, "{}"), nil
		}
	})
	g := r3AuthNewFakeOAuth(t, &clock, rt)

	// Exact ReadSession expiry boundary: <= now+30 rejected, == now+31 accepted.
	sealSess := func(email, tok string, exp int64) *http.Cookie {
		t.Helper()
		sealed, err := g.sealJSONWithAAD(GoogleOAuthSession{Email: email, AccessToken: tok, ExpiresAt: exp}, oauthAADSession)
		if err != nil {
			t.Fatalf("seal session: %v", err)
		}
		return &http.Cookie{Name: GoogleOAuthCookieName, Value: sealed}
	}
	reqWithCookie := func(c *http.Cookie) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
		r.AddCookie(c)
		return r
	}

	if _, ok := g.ReadSession(reqWithCookie(sealSess("u@example.test", "tok", base.Unix()+30))); ok {
		t.Fatal("ReadSession accepted ExpiresAt == now+30, want rejected")
	}
	if _, ok := g.ReadSession(reqWithCookie(sealSess("u@example.test", "tok", base.Unix()+31))); !ok {
		t.Fatal("ReadSession rejected ExpiresAt == now+31, want accepted")
	}

	// Exact access token & email length limits and unsafe characters.
	maxEmail := strings.Repeat("a", maxOAuthEmailLen-len("@example.test")) + "@example.test"
	overEmail := maxEmail + "x"
	if _, ok := g.ReadSession(reqWithCookie(sealSess(maxEmail, "tok", base.Unix()+120))); !ok {
		t.Fatal("ReadSession rejected exact maxOAuthEmailLen")
	}
	if _, ok := g.ReadSession(reqWithCookie(sealSess(overEmail, "tok", base.Unix()+120))); ok {
		t.Fatal("ReadSession accepted maxOAuthEmailLen+1")
	}
	if _, ok := g.ReadSession(reqWithCookie(sealSess("u@example.test", strings.Repeat("t", maxOAuthAccessTokenLen), base.Unix()+120))); !ok {
		t.Fatal("ReadSession rejected exact maxOAuthAccessTokenLen")
	}
	if _, ok := g.ReadSession(reqWithCookie(sealSess("u@example.test", strings.Repeat("t", maxOAuthAccessTokenLen+1), base.Unix()+120))); ok {
		t.Fatal("ReadSession accepted maxOAuthAccessTokenLen+1")
	}
	for _, badTok := range []string{"a b", "a\nb", "a\x00b", "a\x7fb", "   "} {
		if _, ok := g.ReadSession(reqWithCookie(sealSess("u@example.test", badTok, base.Unix()+120))); ok {
			t.Errorf("ReadSession accepted unsafe token %q", badTok)
		}
	}

	// HandleDisconnect skips revoke for wrong-AAD cookie and unsafe token, revokes valid token.
	stateAAD, _ := g.sealJSONWithAAD(GoogleOAuthSession{Email: "u@example.test", AccessToken: "wrong-aad", ExpiresAt: base.Unix() + 120}, oauthAADState)
	for _, tc := range []struct {
		name       string
		cookie     *http.Cookie
		wantRevoke int32
	}{
		{"wrong_aad", &http.Cookie{Name: GoogleOAuthCookieName, Value: stateAAD}, 0},
		{"unsafe_tok", sealSess("u@example.test", "bad\ntok", base.Unix()+120), 0},
		{"valid_tok", sealSess("u@example.test", "good-tok", base.Unix()+120), 1},
	} {
		revokeCount.Store(0)
		lastRevoked.Store("")
		req := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/oauth/google/disconnect", nil)
		req.RemoteAddr = "127.0.0.1:9999"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(tc.cookie)
		rec := httptest.NewRecorder()
		g.HandleDisconnect()(rec, req)
		res := rec.Result()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s status=%d, want 200", tc.name, res.StatusCode)
		}
		cleared := r3AuthFindCookie(res, GoogleOAuthCookieName)
		if cleared == nil || cleared.MaxAge != -1 || !cleared.Secure {
			t.Fatalf("%s session cookie not cleared properly: %+v", tc.name, cleared)
		}
		if revokeCount.Load() != tc.wantRevoke {
			t.Fatalf("%s revokeCount=%d, want %d", tc.name, revokeCount.Load(), tc.wantRevoke)
		}
	}
	if lastRevoked.Load() != "good-tok" {
		t.Fatalf("lastRevoked=%v, want good-tok", lastRevoked.Load())
	}

	// redirectURL precedence and sanitizeHostHeader boundaries.
	g2 := r3AuthNewFakeOAuth(t, &clock, nil)
	g2.cfg.RedirectURL = ""
	g2.cfg.PublicBaseURL = "https://base.example.test///"
	rBase := httptest.NewRequest(http.MethodGet, "http://ignored.example.test/", nil)
	if got := g2.redirectURL(rBase); got != "https://base.example.test/api/oauth/google/callback" {
		t.Fatalf("PublicBaseURL redirectURL=%q", got)
	}
	g2.cfg.PublicBaseURL = ""
	rUntrusted := httptest.NewRequest(http.MethodGet, "http://real.example.test/", nil)
	rUntrusted.RemoteAddr = "198.51.100.20:1234"
	rUntrusted.Header.Set("X-Forwarded-Host", "evil.example.test")
	rUntrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := g2.redirectURL(rUntrusted); got != "http://real.example.test/api/oauth/google/callback" {
		t.Fatalf("untrusted proxy redirectURL=%q, want http://real.example.test/api/oauth/google/callback", got)
	}
	rTrusted := httptest.NewRequest(http.MethodGet, "http://internal:8080/", nil)
	rTrusted.RemoteAddr = "100.64.0.1:1234"
	rTrusted.Header.Set("X-Forwarded-Host", "app.example.test, proxy.example.test")
	rTrusted.Header.Set("X-Forwarded-Proto", "https, http")
	if got := g2.redirectURL(rTrusted); got != "https://app.example.test/api/oauth/google/callback" {
		t.Fatalf("trusted CGNAT proxy redirectURL=%q", got)
	}
	for _, badHost := range []string{"", "a b", "evil.com/path", "user@host", "host?q=1", "host#f", "a\r\nb", strings.Repeat("a", 254)} {
		if got := sanitizeHostHeader(badHost); got != "" {
			t.Errorf("sanitizeHostHeader(%q)=%q, want empty", badHost, got)
		}
	}
}

func TestR3OAuthExchangeAndUserInfoEdges(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(base.UnixNano())

	t.Run("exchange_code_token_type_and_size_bounds", func(t *testing.T) {
		cases := []struct {
			name    string
			body    string
			wantErr bool
		}{
			{"empty_token_type_ok", `{"access_token":"abc","expires_in":60}`, false},
			{"mixed_case_bearer_ok", `{"access_token":"abc","token_type":"BeArEr"}`, false},
			{"unsupported_token_type", `{"access_token":"abc","token_type":"MAC"}`, true},
			{"exact_max_access_token", `{"access_token":"` + strings.Repeat("a", maxOAuthAccessTokenLen) + `"}`, false},
			{"oversized_access_token", `{"access_token":"` + strings.Repeat("a", maxOAuthAccessTokenLen+1) + `"}`, true},
			{"unsafe_access_token", `{"access_token":"tok with space"}`, true},
			{"exact_max_id_token", `{"access_token":"abc","id_token":"` + strings.Repeat("b", maxOAuthIDTokenLen) + `"}`, false},
			{"oversized_id_token", `{"access_token":"abc","id_token":"` + strings.Repeat("b", maxOAuthIDTokenLen+1) + `"}`, true},
		}
		for _, tc := range cases {
			rt := r3AuthRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return r3AuthJSONResp(http.StatusOK, tc.body), nil
			})
			g := r3AuthNewFakeOAuth(t, &clock, rt)
			_, err := g.exchangeCode(context.Background(), "code", "https://quiz.example.test/cb", "ver")
			if (err != nil) != tc.wantErr {
				t.Errorf("%s err=%v, wantErr=%v", tc.name, err, tc.wantErr)
			}
		}
	})

	t.Run("fetch_user_email_validation_and_normalization", func(t *testing.T) {
		maxEmail := strings.Repeat("u", maxOAuthEmailLen-len("@example.test")) + "@example.test"
		cases := []struct {
			name      string
			body      string
			wantEmail string
			wantErr   bool
		}{
			{"normalized_ok", `{"email":"  Host@Example.Test  ","email_verified":true}`, "host@example.test", false},
			{"unverified", `{"email":"host@example.test","email_verified":false}`, "", true},
			{"missing_at", `{"email":"invalid-email","email_verified":true}`, "", true},
			{"exact_max_email", `{"email":"` + maxEmail + `","email_verified":true}`, maxEmail, false},
			{"oversized_email", `{"email":"x` + maxEmail + `","email_verified":true}`, "", true},
			{"unsafe_email", `{"email":"bad @example.test","email_verified":true}`, "", true},
		}
		for _, tc := range cases {
			rt := r3AuthRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return r3AuthJSONResp(http.StatusOK, tc.body), nil
			})
			g := r3AuthNewFakeOAuth(t, &clock, rt)
			got, err := g.fetchUserEmail(context.Background(), "tok")
			if (err != nil) != tc.wantErr || got != tc.wantEmail {
				t.Errorf("%s got=(%q, %v), want (%q, wantErr=%v)", tc.name, got, err, tc.wantEmail, tc.wantErr)
			}
		}
	})
}

func TestR3IAPCooldownBoundariesColdStartAndSingleflightCancel(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	k1 := r3AuthMustES256Key(t)
	k2 := r3AuthMustES256Key(t)

	t.Run("cold_start_failure_does_not_engage_cooldown", func(t *testing.T) {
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
			Transport: r3AuthRoundTripFunc(func(*http.Request) (*http.Response, error) {
				n := fetches.Add(1)
				if n == 1 {
					return r3AuthJSONResp(http.StatusServiceUnavailable, "{}"), nil
				}
				return r3AuthJSONResp(http.StatusOK, r3AuthJWKSetJSON(t, map[string]*ecdsa.PublicKey{"kid-1": &k1.PublicKey})), nil
			}),
		}

		tok1 := r3AuthSignJWT(t, k1,
			map[string]any{"alg": "ES256", "kid": "kid-1"},
			map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/quiz", "email": "admin@example.test", "iat": base.Unix(), "exp": base.Add(time.Minute).Unix()},
		)
		if _, err := v.VerifyToken(context.Background(), tok1, base); err == nil {
			t.Fatal("expected cold-start 503 failure")
		}
		// Immediately retry without advancing clock: cold-start failure must NOT lock out fetches.
		if _, err := v.VerifyToken(context.Background(), tok1, base); err != nil {
			t.Fatalf("expected immediate retry to succeed after cold-start failure, got %v", err)
		}
		if fetches.Load() != 2 {
			t.Fatalf("fetches=%d, want 2", fetches.Load())
		}
	})

	t.Run("warm_cache_exact_cooldown_boundary_and_stale_fallback", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(base.UnixNano())
		var fetches atomic.Int32
		var failNext atomic.Bool

		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
		v.httpClient = &http.Client{
			Transport: r3AuthRoundTripFunc(func(*http.Request) (*http.Response, error) {
				fetches.Add(1)
				if failNext.Load() {
					return r3AuthJSONResp(http.StatusInternalServerError, "{}"), nil
				}
				if fetches.Load() >= 3 {
					return r3AuthJSONResp(http.StatusOK, r3AuthJWKSetJSON(t, map[string]*ecdsa.PublicKey{
						"kid-1": &k1.PublicKey,
						"kid-2": &k2.PublicKey,
					})), nil
				}
				return r3AuthJSONResp(http.StatusOK, r3AuthJWKSetJSON(t, map[string]*ecdsa.PublicKey{"kid-1": &k1.PublicKey})), nil
			}),
		}

		makeTok := func(priv *ecdsa.PrivateKey, kid string, now time.Time) string {
			return r3AuthSignJWT(t, priv,
				map[string]any{"alg": "ES256", "kid": kid},
				map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/quiz", "email": "admin@example.test", "iat": now.Unix(), "exp": now.Add(time.Minute).Unix()},
			)
		}

		// Initial warm fetch succeeds (fetch #1).
		if _, err := v.VerifyToken(context.Background(), makeTok(k1, "kid-1", base), base); err != nil {
			t.Fatalf("warm fetch failed: %v", err)
		}
		if fetches.Load() != 1 {
			t.Fatalf("fetches=%d, want 1", fetches.Load())
		}

		// Advance to cooldown - 1ns: unknown kid must NOT trigger a second fetch.
		before := base.Add(jwkRefreshCooldown - time.Nanosecond)
		clock.Store(before.UnixNano())
		if _, err := v.VerifyToken(context.Background(), makeTok(k2, "kid-2", before), before); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("at cooldown-1ns err=%v, want ErrIAPUnknownKey", err)
		}
		if fetches.Load() != 1 {
			t.Fatalf("cooldown-1ns triggered fetch: count=%d, want 1", fetches.Load())
		}

		// Advance to exact cooldown boundary while upstream returns 500 (fetch #2).
		// Warm cache engages cooldown again and stale key still verifies after cache TTL.
		atBoundary := base.Add(jwkRefreshCooldown)
		clock.Store(atBoundary.UnixNano())
		failNext.Store(true)
		if _, err := v.VerifyToken(context.Background(), makeTok(k2, "kid-2", atBoundary), atBoundary); err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("failed refresh with warm cache err=%v, want upstream 500 error", err)
		}
		if fetches.Load() != 2 {
			t.Fatalf("fetches=%d, want 2", fetches.Load())
		}
		// Immediately after failed refresh, unknown kid is still suppressed by cooldown.
		if _, err := v.VerifyToken(context.Background(), makeTok(k2, "kid-2", atBoundary), atBoundary); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("cooldown after failed refresh err=%v, want ErrIAPUnknownKey", err)
		}
		if fetches.Load() != 2 {
			t.Fatalf("expected cooldown to suppress fetch #3, got %d", fetches.Load())
		}

		// Recover upstream, advance past cache TTL and second cooldown: kid-2 is loaded (fetch #3).
		failNext.Store(false)
		after := atBoundary.Add(jwkRefreshCooldown)
		clock.Store(after.UnixNano())
		if _, err := v.VerifyToken(context.Background(), makeTok(k2, "kid-2", after), after); err != nil {
			t.Fatalf("rotated kid-2 failed after recovery: %v", err)
		}
		if fetches.Load() != 3 {
			t.Fatalf("fetches=%d, want 3", fetches.Load())
		}
	})

	t.Run("singleflight_leader_cancel_still_populates_cache_waiter_cancels_cleanly", func(t *testing.T) {
		var clock atomic.Int64
		clock.Store(base.UnixNano())
		started := make(chan struct{})
		release := make(chan struct{})
		var fetches atomic.Int32
		var leaderCtxCanceled atomic.Bool

		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "/projects/1/apps/quiz",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
		v.httpClient = &http.Client{
			Transport: r3AuthRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				fetches.Add(1)
				close(started)
				<-release
				// Fetch context must NOT be cancelled even though leader cancelled.
				if req.Context().Err() != nil {
					leaderCtxCanceled.Store(true)
				}
				return r3AuthJSONResp(http.StatusOK, r3AuthJWKSetJSON(t, map[string]*ecdsa.PublicKey{"kid-1": &k1.PublicKey})), nil
			}),
		}

		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		waiterCtx, cancelWaiter := context.WithCancel(context.Background())
		defer cancelLeader()
		defer cancelWaiter()

		leaderErr := make(chan error, 1)
		waiterErr := make(chan error, 1)

		go func() { leaderErr <- v.refreshKeys(leaderCtx) }()
		<-started
		go func() { waiterErr <- v.refreshKeys(waiterCtx) }()

		// Cancel waiter while fetch is blocked -> waiter must exit immediately with context.Canceled.
		cancelWaiter()
		if err := <-waiterErr; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter err=%v, want context.Canceled", err)
		}

		// Cancel leader context too; underlying fetch uses context.WithoutCancel so it completes cleanly.
		cancelLeader()
		close(release)
		if err := <-leaderErr; err != nil {
			t.Fatalf("leader err=%v, want nil (WithoutCancel)", err)
		}
		if leaderCtxCanceled.Load() {
			t.Fatal("fetch context was unexpectedly cancelled when leader cancelled")
		}
		if fetches.Load() != 1 {
			t.Fatalf("fetches=%d, want 1", fetches.Load())
		}
		v.mu.RLock()
		_, hasKey := v.keys["kid-1"]
		v.mu.RUnlock()
		if !hasKey {
			t.Fatal("expected kid-1 to be cached after leader cancel")
		}
	})
}

func TestR3SessionProxySkewAndOverflowBoundaries(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	signer, err := NewSigner("r3-session-secret-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return base }

	// Negative/zero TTL falls back to DefaultSessionTTL.
	tokZero := signer.SignHostWithTTL("ab12cd", 0)
	tokNeg := signer.SignHostWithTTL("ab12cd", -5*time.Minute)
	for _, tok := range []string{tokZero, tokNeg} {
		if _, _, ok := signer.VerifyAt(tok, "AB12CD", base.Add(DefaultSessionTTL-time.Second)); !ok {
			t.Fatalf("token %q rejected 1s before DefaultSessionTTL expiry", tok)
		}
		if _, _, ok := signer.VerifyAt(tok, "AB12CD", base.Add(DefaultSessionTTL)); ok {
			t.Fatalf("token %q accepted at exact expiry boundary", tok)
		}
	}

	// Exact exp == unixNow vs exp == unixNow + 1.
	shortTok := signer.SignPlayerWithTTL("ab12cd", "player-1", 10*time.Second)
	if role, pid, ok := signer.VerifyAt(shortTok, "ab12cd", base.Add(9*time.Second)); !ok || role != RolePlayer || pid != "player-1" {
		t.Fatalf("VerifyAt(+9s) = (%q, %q, %v), want (player, player-1, true)", role, pid, ok)
	}
	if _, _, ok := signer.VerifyAt(shortTok, "ab12cd", base.Add(10*time.Second)); ok {
		t.Fatal("VerifyAt(+10s exact exp) accepted, want rejected")
	}

	// ProxyAssertion exact +-60s skew, leading zero rejection, uppercase hex rejection.
	secret := []byte("r3-proxy-hmac-secret-bytes")
	jwt := "hdr.pay.sig"
	pa := SignProxyAssertion(secret, jwt, base)
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"exact_minus_60s", base.Add(-proxyAuthMaxSkewSec * time.Second), true},
		{"minus_61s", base.Add(-(proxyAuthMaxSkewSec + 1) * time.Second), false},
		{"exact_plus_60s", base.Add(proxyAuthMaxSkewSec * time.Second), true},
		{"plus_61s", base.Add((proxyAuthMaxSkewSec + 1) * time.Second), false},
	} {
		if got := VerifyProxyAssertion(secret, jwt, pa, tc.at); got != tc.want {
			t.Errorf("VerifyProxyAssertion(%s)=%v, want %v", tc.name, got, tc.want)
		}
	}
	parts := strings.Split(pa, ".")
	if VerifyProxyAssertion(secret, jwt, "0"+parts[0]+"."+parts[1], base) {
		t.Error("VerifyProxyAssertion accepted leading zero timestamp")
	}
	if VerifyProxyAssertion(secret, jwt, parts[0]+"."+strings.ToUpper(parts[1]), base) {
		t.Error("VerifyProxyAssertion accepted uppercase hex MAC")
	}

	// Overflow guards on isExpiredWithSkew / isFutureWithSkew.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64+29, 30) {
		t.Error("isExpiredWithSkew overflowed near MinInt64")
	}
	if !isExpiredWithSkew(math.MinInt64, math.MinInt64+30, 30) {
		t.Error("isExpiredWithSkew failed exact MinInt64+30 check")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64-29, 30) {
		t.Error("isFutureWithSkew overflowed near MaxInt64")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64-30, 30) {
		t.Error("isFutureWithSkew should be false when ts == unixNow+skew")
	}
	if !isFutureWithSkew(math.MaxInt64, math.MaxInt64-31, 30) {
		t.Error("isFutureWithSkew failed exact MaxInt64-31 check")
	}

	// IsTrustedProxyAddr CGNAT & IPv4-mapped IPv6 boundaries.
	addrCases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"::1", true},
		{"10.0.0.1:443", true},
		{"172.16.0.1:443", true},
		{"192.168.1.5:443", true},
		{"169.254.1.1:443", true},
		{"100.63.255.255:443", false},
		{"100.64.0.0:443", true},
		{"100.127.255.255:443", true},
		{"100.128.0.0:443", false},
		{"203.0.113.10:443", false},
		{"[::ffff:10.0.0.2]:8080", true},
		{"not-an-ip", false},
	}
	for _, tc := range addrCases {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q)=%v, want %v", tc.addr, got, tc.want)
		}
	}

	// KeyMaterial stability & non-nil clone check.
	km1 := signer.KeyMaterial()
	km2 := signer.KeyMaterial()
	if !bytes.Equal(km1, km2) || len(km1) != sha256.Size {
		t.Fatalf("KeyMaterial mismatch: len=%d", len(km1))
	}
}

func TestR3AuthConcurrentClockAndCooldownRace(t *testing.T) {
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(base.UnixNano())

	priv := r3AuthMustES256Key(t)
	var jwkFetches atomic.Int32
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/quiz",
		AdminEmails:       ParseAdminEmails("admin@example.test"),
		JWKURL:            "https://jwks.example.test/keys",
		ProxySharedSecret: []byte("r3-race-proxy-secret"),
	})
	v.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	v.httpClient = &http.Client{
		Transport: r3AuthRoundTripFunc(func(*http.Request) (*http.Response, error) {
			jwkFetches.Add(1)
			return r3AuthJSONResp(http.StatusOK, r3AuthJWKSetJSON(t, map[string]*ecdsa.PublicKey{"kid-1": &priv.PublicKey})), nil
		}),
	}

	rt := r3AuthRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://oauth2.example.test/token":
			return r3AuthJSONResp(http.StatusOK, `{"access_token":"race-tok","expires_in":600,"token_type":"Bearer"}`), nil
		case "https://openidconnect.example.test/v1/userinfo":
			return r3AuthJSONResp(http.StatusOK, `{"email":"admin@example.test","email_verified":true}`), nil
		case "https://oauth2.example.test/revoke":
			return r3AuthJSONResp(http.StatusOK, "{}"), nil
		default:
			return r3AuthJSONResp(http.StatusNotFound, "{}"), nil
		}
	})
	g := r3AuthNewFakeOAuth(t, &clock, rt)
	signer, err := NewSigner("r3-race-session-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	const workers = 12
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				// Advance shared fake clock within 30s so concurrent goroutines stay inside
				// both IAP 30s clock skew and proxy assertion +-60s skew without wall sleeps.
				step := time.Duration((id+j)%25) * time.Second
				now := base.Add(step)
				clock.Store(now.UnixNano())

				// Session sign/verify.
				sTok := signer.SignPlayer("ROOM42", "p-"+strconv.Itoa(id))
				if role, pid, ok := signer.VerifyAt(sTok, "room42", now); !ok || role != RolePlayer || pid != "p-"+strconv.Itoa(id) {
					t.Errorf("worker %d verify failed: (%q, %q, %v)", id, role, pid, ok)
					return
				}

				// IAP verify with proxy assertion.
				jwt := r3AuthSignJWT(t, priv,
					map[string]any{"alg": "ES256", "kid": "kid-1"},
					map[string]any{"iss": iapIssuer, "aud": "/projects/1/apps/quiz", "email": "admin@example.test", "iat": base.Unix(), "exp": base.Add(2 * time.Minute).Unix()},
				)
				pa := SignProxyAssertion([]byte("r3-race-proxy-secret"), jwt, now)
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start", nil)
				req.Header.Set(ProxyIAPAssertionHeader, jwt)
				req.Header.Set(ProxyAuthHeader, pa)
				rec := httptest.NewRecorder()
				g.HandleStart(v)(rec, req)
				res := rec.Result()
				if res.StatusCode != http.StatusFound {
					t.Errorf("worker %d HandleStart status=%d, want 302", id, res.StatusCode)
					return
				}
				stateCookie := r3AuthFindCookie(res, oauthStateCookieName)
				if stateCookie == nil {
					t.Errorf("worker %d missing state cookie", id)
					return
				}
				loc, _ := url.Parse(res.Header.Get("Location"))
				cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state="+loc.Query().Get("state")+"&code=ok", nil)
				cbReq.Header.Set(ProxyIAPAssertionHeader, jwt)
				cbReq.Header.Set(ProxyAuthHeader, pa)
				cbReq.AddCookie(stateCookie)
				cbRec := httptest.NewRecorder()
				g.HandleCallback(v)(cbRec, cbReq)
				cbRes := cbRec.Result()
				sessCookie := r3AuthFindCookie(cbRes, GoogleOAuthCookieName)
				if sessCookie == nil {
					t.Errorf("worker %d missing session cookie (loc=%q)", id, cbRes.Header.Get("Location"))
					return
				}
				rdReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/", nil)
				rdReq.AddCookie(sessCookie)
				if _, ok := g.ReadSession(rdReq); !ok {
					t.Errorf("worker %d ReadSession failed", id)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	if jwkFetches.Load() != 1 {
		t.Fatalf("expected single coalesced JWK fetch under race, got %d", jwkFetches.Load())
	}
}
