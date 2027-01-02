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
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func r275SignIAPJWT(t *testing.T, priv *ecdsa.PrivateKey, header map[string]any, claims map[string]any) string {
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
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r275JWKJSON(t *testing.T, kid string, pub *ecdsa.PublicKey) map[string]any {
	t.Helper()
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

func TestAuthHardenR275SessionTTLExactExpiryUnicodeAndNilSafety(t *testing.T) {
	t.Run("nil signer methods fail closed", func(t *testing.T) {
		var nilSigner *Signer
		if nilSigner.SignHost("ABCD") != "" || nilSigner.SignHostWithTTL("ABCD", time.Minute) != "" {
			t.Fatal("nil signer must return empty host token")
		}
		if nilSigner.SignPlayer("ABCD", "p1") != "" || nilSigner.SignPlayerWithTTL("ABCD", "p1", time.Minute) != "" {
			t.Fatal("nil signer must return empty player token")
		}
		if _, _, ok := nilSigner.Verify("x", "ABCD"); ok {
			t.Fatal("nil signer Verify must return false")
		}
		if _, _, ok := nilSigner.VerifyAt("x", "ABCD", time.Now()); ok {
			t.Fatal("nil signer VerifyAt must return false")
		}
		if nilSigner.KeyMaterial() != nil {
			t.Fatal("nil signer KeyMaterial must be nil")
		}
	})

	t.Run("TTL default exact expiry leading zero uppercase MAC and max length", func(t *testing.T) {
		base := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
		s, err := NewSigner("r275-session-secret-material")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		s.now = func() time.Time { return base }

		// ttl <= 0 falls back to DefaultSessionTTL (24h).
		hTok := s.SignHostWithTTL("room1", 0)
		if _, _, ok := s.VerifyAt(hTok, "ROOM1", base.Add(DefaultSessionTTL-time.Second)); !ok {
			t.Fatal("expected default TTL token valid at exp-1s")
		}
		if _, _, ok := s.VerifyAt(hTok, "ROOM1", base.Add(DefaultSessionTTL)); ok {
			t.Fatal("expected default TTL token expired exactly at exp")
		}
		pTok := s.SignPlayerWithTTL("room1", "player-1", -5*time.Second)
		if role, pid, ok := s.VerifyAt(pTok, "ROOM1", base.Add(DefaultSessionTTL-time.Second)); !ok || role != RolePlayer || pid != "player-1" {
			t.Fatalf("unexpected default TTL player verify: role=%q pid=%q ok=%v", role, pid, ok)
		}

		// Uppercase hex MAC rejected.
		parts := strings.Split(hTok, "|")
		parts[3] = strings.ToUpper(parts[3])
		if _, _, ok := s.VerifyAt(strings.Join(parts, "|"), "ROOM1", base); ok {
			t.Fatal("uppercase MAC must be rejected")
		}

		// Leading-zero exp rejected even with a valid MAC.
		forgedPayload := "h|ROOM1|0" + parts[2]
		forged := forgedPayload + "|" + s.macHex(forgedPayload)
		if _, _, ok := s.VerifyAt(forged, "ROOM1", base); ok {
			t.Fatal("leading-zero exp must be rejected")
		}

		// Non-ASCII Unicode folding does not alias ASCII room codes.
		for _, pair := range [][2]string{{"aß", "ASS"}, {"aı", "AI"}, {"aſ", "AS"}} {
			tok := s.SignHost(pair[0])
			if _, _, ok := s.VerifyAt(tok, pair[1], base); ok {
				t.Fatalf("unicode room %q must not alias ASCII %q", pair[0], pair[1])
			}
		}

		// Exact maxSessionTokenLen boundary.
		// Payload format: "p|R|" + playerID + "|" + exp(10) + "|" + mac(64) => overhead 4 + 10 + 1 + 64 + 1 = 80
		prefix := "p|R||" + "1798891200|" + strings.Repeat("a", 64)
		exactPIDLen := maxSessionTokenLen - len(prefix)
		if tok := s.SignPlayerWithTTL("R", strings.Repeat("x", exactPIDLen), time.Hour); len(tok) != maxSessionTokenLen {
			t.Fatalf("exact length token len=%d, want %d", len(tok), maxSessionTokenLen)
		} else if _, _, ok := s.VerifyAt(tok, "R", base); !ok {
			t.Fatal("exact maxSessionTokenLen token must verify")
		}
		if tok := s.SignPlayerWithTTL("R", strings.Repeat("x", exactPIDLen+1), time.Hour); tok != "" {
			t.Fatalf("oversized token must return empty, got len=%d", len(tok))
		}
	})

	t.Run("SetHostCookie and SetPlayerCookie enforce attributes and HTTPS tracking", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "http://quiz.example.invalid/", nil)
		req.RemoteAddr = "203.0.113.10:5555" // untrusted peer
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		SetHostCookie(rec, req, "tok-h")
		SetPlayerCookie(rec, req, "tok-p")
		cookies := rec.Result().Cookies()
		if len(cookies) != 2 {
			t.Fatalf("got %d cookies, want 2", len(cookies))
		}
		for _, c := range cookies {
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.MaxAge != 86400 {
				t.Fatalf("unexpected cookie attributes: %+v", c)
			}
			if c.Secure {
				t.Fatalf("untrusted X-Forwarded-Proto must not set Secure cookie: %+v", c)
			}
		}
	})
}

func TestAuthHardenR275IAPOverflowSingleflightAndHeaderPrecedence(t *testing.T) {
	t.Run("skew helpers avoid int64 overflow", func(t *testing.T) {
		if isExpiredWithSkew(math.MinInt64, math.MinInt64+10, 30) {
			t.Fatal("isExpiredWithSkew underflowed")
		}
		if isFutureWithSkew(math.MaxInt64, math.MaxInt64-10, 30) {
			t.Fatal("isFutureWithSkew overflowed")
		}
	})

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	baseNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	proxySecret := []byte("r275-shared-proxy-secret-value")

	var fetchCount atomic.Int32
	fetchStarted := make(chan struct{}, 1)
	releaseFetch := make(chan struct{})
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := fetchCount.Add(1)
		if n == 1 {
			select {
			case fetchStarted <- struct{}{}:
			default:
			}
			<-releaseFetch
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []any{r275JWKJSON(t, "k1", &priv.PublicKey)},
		})
	}))
	defer jwkSrv.Close()

	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/a, /projects/2/apps/b",
		AdminEmails:       ParseAdminEmails("admin@example.invalid,keith@example.invalid"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: proxySecret,
	})
	verifier.now = func() time.Time { return baseNow }

	t.Run("refreshKeys singleflights concurrent callers and isolates waiter cancel", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make([]error, 6)
		for i := range 5 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				errs[idx] = verifier.refreshKeys(t.Context())
			}(i)
		}
		<-fetchStarted
		cancelCtx, cancel := context.WithCancel(t.Context())
		cancel()
		errs[5] = verifier.refreshKeys(cancelCtx)
		if !errors.Is(errs[5], context.Canceled) {
			t.Fatalf("canceled waiter got %v, want context.Canceled", errs[5])
		}
		close(releaseFetch)
		wg.Wait()
		for i := range 5 {
			if errs[i] != nil {
				t.Fatalf("waiter %d got unexpected err: %v", i, errs[i])
			}
		}
		if got := fetchCount.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced fetch, got %d", got)
		}
		// Cooldown prevents repeat fetch when keys are already cached.
		if err := verifier.refreshKeys(t.Context()); err != nil {
			t.Fatalf("cooldown refresh err: %v", err)
		}
		if got := fetchCount.Load(); got != 1 {
			t.Fatalf("expected cooldown to skip fetch, got %d", got)
		}
	})

	t.Run("VerifyRequest direct header takes precedence and VerifyToken enforces crit nbf and Kelvin folding", func(t *testing.T) {
		validJWT := r275SignIAPJWT(t, priv,
			map[string]any{"alg": "ES256", "kid": "k1"},
			map[string]any{
				"iss":   iapIssuer,
				"aud":   "/projects/2/apps/b",
				"sub":   "accounts.google.com:123",
				"email": "ADMIN@EXAMPLE.INVALID",
				"iat":   baseNow.Unix() - 5,
				"exp":   baseNow.Unix() + 60,
			},
		)
		// Direct invalid header must NOT fall back to valid proxy attestation.
		rPrec := httptest.NewRequest(http.MethodGet, "/", nil)
		rPrec.Header.Set(IAPAssertionHeader, "not-a-jwt")
		rPrec.Header.Set(ProxyIAPAssertionHeader, validJWT)
		rPrec.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, validJWT, baseNow))
		if _, err := verifier.VerifyRequest(t.Context(), rPrec); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("expected ErrIAPInvalidToken when direct header invalid, got %v", err)
		}

		// Empty + single valid direct header is accepted.
		rEmptyPlusOne := httptest.NewRequest(http.MethodGet, "/", nil)
		rEmptyPlusOne.Header.Add(IAPAssertionHeader, "   ")
		rEmptyPlusOne.Header.Add(IAPAssertionHeader, validJWT)
		if ident, err := verifier.VerifyRequest(t.Context(), rEmptyPlusOne); err != nil || !ident.IsAdmin {
			t.Fatalf("expected valid admin ident, got %+v err=%v", ident, err)
		}

		// crit header rejected.
		critJWT := r275SignIAPJWT(t, priv,
			map[string]any{"alg": "ES256", "kid": "k1", "crit": []string{"exp"}},
			map[string]any{
				"iss": iapIssuer, "aud": "/projects/1/apps/a", "sub": "s", "email": "admin@example.invalid",
				"iat": baseNow.Unix() - 5, "exp": baseNow.Unix() + 60,
			},
		)
		if _, err := verifier.VerifyToken(t.Context(), critJWT, baseNow); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("expected crit JWT rejected, got %v", err)
		}

		// Negative nbf and nbf == exp rejected.
		for _, nbf := range []int64{-1, baseNow.Unix() + 60} {
			nbfJWT := r275SignIAPJWT(t, priv,
				map[string]any{"alg": "ES256", "kid": "k1"},
				map[string]any{
					"iss": iapIssuer, "aud": "/projects/1/apps/a", "sub": "s", "email": "admin@example.invalid",
					"iat": baseNow.Unix() - 5, "nbf": nbf, "exp": baseNow.Unix() + 60,
				},
			)
			if _, err := verifier.VerifyToken(t.Context(), nbfJWT, baseNow); !errors.Is(err, ErrIAPInvalidToken) {
				t.Fatalf("nbf=%d expected ErrIAPInvalidToken, got %v", nbf, err)
			}
		}

		// Kelvin sign U+212A must NOT alias ASCII 'k' in admin allowlist.
		kelvinJWT := r275SignIAPJWT(t, priv,
			map[string]any{"alg": "ES256", "kid": "k1"},
			map[string]any{
				"iss": iapIssuer, "aud": "/projects/1/apps/a", "sub": "s", "email": "\u212aeith@example.invalid",
				"iat": baseNow.Unix() - 5, "exp": baseNow.Unix() + 60,
			},
		)
		if _, err := verifier.VerifyToken(t.Context(), kelvinJWT, baseNow); !errors.Is(err, ErrIAPUnauthorized) {
			t.Fatalf("Kelvin email must not alias ASCII allowlist, got %v", err)
		}
	})

	t.Run("fetchAndStoreKeys ignores redirects and skips non-ES256 entries", func(t *testing.T) {
		redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/other", http.StatusFound)
		}))
		defer redirSrv.Close()
		vRedir := NewIAPVerifier(IAPConfig{JWKURL: redirSrv.URL})
		if err := vRedir.fetchAndStoreKeys(t.Context()); err == nil || !strings.Contains(err.Error(), "302") {
			t.Fatalf("expected redirect rejection status 302, got %v", err)
		}

		mixedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			badAlg := r275JWKJSON(t, "bad-alg", &priv.PublicKey)
			badAlg["alg"] = "RS256"
			badUse := r275JWKJSON(t, "bad-use", &priv.PublicKey)
			badUse["use"] = "enc"
			good := r275JWKJSON(t, "good", &priv.PublicKey)
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{badAlg, badUse, good}})
		}))
		defer mixedSrv.Close()
		vMixed := NewIAPVerifier(IAPConfig{JWKURL: mixedSrv.URL})
		if err := vMixed.fetchAndStoreKeys(t.Context()); err != nil {
			t.Fatalf("fetchAndStoreKeys: %v", err)
		}
		if len(vMixed.keys) != 1 || vMixed.keys["good"] == nil {
			t.Fatalf("expected only 'good' key retained, got %v", vMixed.keys)
		}
	})
}

func TestAuthHardenR275OAuthReturnToErrorSanitizationAndDisconnect(t *testing.T) {
	baseNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

	var revokeHits atomic.Int32
	var revokeSawToken atomic.Value
	revokeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		revokeHits.Add(1)
		_ = r.ParseForm()
		revokeSawToken.Store(r.FormValue("token"))
		w.WriteHeader(http.StatusOK)
	}))
	defer revokeSrv.Close()

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "dummy-oauth-access-r275",
			"expires_in":   3600,
			"token_type":   "Basic",
		})
	}))
	defer tokenSrv.Close()

	oauthMgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-oauth-client-r275",
		ClientSecret: "dummy-oauth-secret-r275",
		AuthURL:      "https://accounts.google.com/o/oauth2/v2/auth",
		TokenURL:     tokenSrv.URL,
		UserInfoURL:  revokeSrv.URL,
		RevokeURL:    revokeSrv.URL,
		CookieKey:    []byte("r275-oauth-cookie-master-key"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauthMgr.now = func() time.Time { return baseNow }

	t.Run("ReadSession enforces AAD isolation exact expiry email and token bounds", func(t *testing.T) {
		sealedState, err := oauthMgr.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "host@example.invalid",
			AccessToken: "dummy-oauth-tok-1",
			ExpiresAt:   baseNow.Unix() + 300,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}
		rCrossAAD := httptest.NewRequest(http.MethodGet, "/", nil)
		rCrossAAD.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedState})
		if _, ok := oauthMgr.ReadSession(rCrossAAD); ok {
			t.Fatal("state AAD ciphertext must not decrypt as session cookie")
		}

		checkSess := func(label string, sess GoogleOAuthSession, wantOK bool) {
			t.Helper()
			sealed, err := oauthMgr.sealJSONWithAAD(sess, oauthAADSession)
			if err != nil {
				t.Fatalf("%s seal: %v", label, err)
			}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
			if _, ok := oauthMgr.ReadSession(r); ok != wantOK {
				t.Fatalf("%s: got ok=%v, want %v", label, ok, wantOK)
			}
		}

		checkSess("exp == now+30", GoogleOAuthSession{Email: "a@example.invalid", AccessToken: "tok", ExpiresAt: baseNow.Unix() + 30}, false)
		checkSess("exp == now+31", GoogleOAuthSession{Email: "a@example.invalid", AccessToken: "tok", ExpiresAt: baseNow.Unix() + 31}, true)
		checkSess("double @ email", GoogleOAuthSession{Email: "a@b@example.invalid", AccessToken: "tok", ExpiresAt: baseNow.Unix() + 120}, false)
		checkSess("control char token", GoogleOAuthSession{Email: "a@example.invalid", AccessToken: "tok\nbad", ExpiresAt: baseNow.Unix() + 120}, false)
		checkSess("oversize token", GoogleOAuthSession{Email: "a@example.invalid", AccessToken: strings.Repeat("t", maxOAuthAccessTokenLen+1), ExpiresAt: baseNow.Unix() + 120}, false)
	})

	t.Run("HandleCallback clears state cookie sanitizes error and enforces code length", func(t *testing.T) {
		sealedState, err := oauthMgr.sealJSONWithAAD(oauthStatePayload{
			State:        "state-r275",
			CodeVerifier: "verifier-r275",
			ReturnTo:     "//evil.example.invalid/phish",
			ExpiresAt:    baseNow.Unix() + 300,
		}, oauthAADState)
		if err != nil {
			t.Fatalf("seal state: %v", err)
		}

		// Oversized error param collapses to oauth_error and return_to sanitizes to "/".
		rErr := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=state-r275&error="+url.QueryEscape(strings.Repeat("e", 65)), nil)
		rErr.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
		rec := httptest.NewRecorder()
		oauthMgr.HandleCallback(nil).ServeHTTP(rec, rErr)
		if loc := rec.Header().Get("Location"); loc != "/?oauth_error=oauth_error" {
			t.Fatalf("got Location %q, want /?oauth_error=oauth_error", loc)
		}
		var cleared bool
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName && c.MaxAge == -1 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("expected sq_oauth_state cookie cleared on error redirect")
		}

		// Oversized code rejected.
		rCode := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state=state-r275&code="+strings.Repeat("c", maxOAuthCodeLen+1), nil)
		rCode.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
		rec = httptest.NewRecorder()
		oauthMgr.HandleCallback(nil).ServeHTTP(rec, rCode)
		if loc := rec.Header().Get("Location"); loc != "/?oauth_error=invalid_code" {
			t.Fatalf("oversized code got Location %q, want /?oauth_error=invalid_code", loc)
		}
	})

	t.Run("exchangeCode rejects unsupported token_type", func(t *testing.T) {
		if _, err := oauthMgr.exchangeCode(t.Context(), "code", "https://quiz.example.invalid/cb", "ver"); err == nil || !strings.Contains(err.Error(), "token type") {
			t.Fatalf("expected unsupported token type error, got %v", err)
		}
	})

	t.Run("HandleDisconnect revokes token even when request context is canceled", func(t *testing.T) {
		sealedSess, err := oauthMgr.sealJSONWithAAD(GoogleOAuthSession{
			Email:       "host@example.invalid",
			AccessToken: "dummy-revoke-tok-r275",
			ExpiresAt:   baseNow.Unix() + 300,
		}, oauthAADSession)
		if err != nil {
			t.Fatalf("seal sess: %v", err)
		}
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil).WithContext(canceledCtx)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedSess})
		rec := httptest.NewRecorder()
		oauthMgr.HandleDisconnect().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d, want 200", rec.Code)
		}
		if revokeHits.Load() != 1 || revokeSawToken.Load() != "dummy-revoke-tok-r275" {
			t.Fatalf("expected revoke call with token, hits=%d tok=%v", revokeHits.Load(), revokeSawToken.Load())
		}
	})

	t.Run("redirectURL precedence and invalid Host fallback", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = "bad.example.invalid:0"
		r.RemoteAddr = "203.0.113.10:1234"
		if got := oauthMgr.redirectURL(r); got != "http://localhost/api/oauth/google/callback" {
			t.Fatalf("invalid Host fallback got %q", got)
		}
		oauthMgr.cfg.PublicBaseURL = "https://quiz.example.invalid/"
		if got := oauthMgr.redirectURL(r); got != "https://quiz.example.invalid/api/oauth/google/callback" {
			t.Fatalf("PublicBaseURL got %q", got)
		}
		oauthMgr.cfg.RedirectURL = "https://explicit.example.invalid/cb"
		if got := oauthMgr.redirectURL(r); got != "https://explicit.example.invalid/cb" {
			t.Fatalf("explicit RedirectURL got %q", got)
		}
	})
}

func TestAuthHardenR275ConcurrentSingleflightOAuthAndSessionRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	baseNow := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{r275JWKJSON(t, "k1", &priv.PublicKey)}})
	}))
	defer jwkSrv.Close()

	secret := []byte("r275-concurrent-proxy-secret")
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/1/apps/a",
		AdminEmails:       ParseAdminEmails("admin@example.invalid"),
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: secret,
	})
	verifier.now = func() time.Time { return baseNow }

	signer, err := NewSigner("r275-concurrent-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return baseNow }

	oauthMgr, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-id-r275",
		ClientSecret: "dummy-sec-r275",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauthMgr.now = func() time.Time { return baseNow }

	validJWT := r275SignIAPJWT(t, priv,
		map[string]any{"alg": "ES256", "kid": "k1"},
		map[string]any{
			"iss": iapIssuer, "aud": "/projects/1/apps/a", "sub": "s", "email": "admin@example.invalid",
			"iat": baseNow.Unix() - 5, "exp": baseNow.Unix() + 600,
		},
	)
	sealedSess, err := oauthMgr.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "admin@example.invalid",
		AccessToken: "dummy-concurrent-tok",
		ExpiresAt:   baseNow.Unix() + 600,
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var wg sync.WaitGroup
	for w := range 10 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				if (id+i)%2 == 0 {
					sig := SignProxyAssertion(secret, validJWT, baseNow)
					if !VerifyProxyAssertion(secret, validJWT, sig, baseNow) {
						t.Errorf("proxy assertion verify failed")
					}
					req := httptest.NewRequest(http.MethodGet, "/", nil)
					req.Header.Set(ProxyIAPAssertionHeader, validJWT)
					req.Header.Set(ProxyAuthHeader, sig)
					if ident, err := verifier.VerifyRequest(t.Context(), req); err != nil || !ident.IsAdmin {
						t.Errorf("VerifyRequest failed: %v %+v", err, ident)
					}
				} else {
					tok := signer.SignPlayer("ROOM", "player-id")
					if role, pid, ok := signer.VerifyAt(tok, "room", baseNow); !ok || role != RolePlayer || pid != "player-id" {
						t.Errorf("VerifyAt failed: role=%q pid=%q ok=%v", role, pid, ok)
					}
					r := httptest.NewRequest(http.MethodGet, "/", nil)
					r.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealedSess})
					if sess, ok := oauthMgr.ReadSession(r); !ok || sess.Email != "admin@example.invalid" {
						t.Errorf("ReadSession failed: ok=%v sess=%+v", ok, sess)
					}
				}
			}
		}(w)
	}
	wg.Wait()
}
