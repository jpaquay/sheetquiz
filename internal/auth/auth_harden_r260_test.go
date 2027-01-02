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
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func r260SignES256JWT(t *testing.T, priv *ecdsa.PrivateKey, headerJSON, claimsJSON string) string {
	t.Helper()
	hEnc := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	cEnc := base64.RawURLEncoding.EncodeToString([]byte(claimsJSON))
	signingInput := hEnc + "." + cEnc
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR260SanitizeHostHeaderPortOnlyAndRedirectBounds(t *testing.T) {
	t.Parallel()

	badHosts := []string{
		"",
		":443",
		":80",
		"[]:443",
		"quiz.example.test:",
		"quiz.example.test:0",
		"quiz.example.test:65536",
		"quiz.example.test:0443",
		"quiz.example.test/path",
		"quiz.example.test?a=1",
		"user@quiz.example.test",
		"quiz\u200b.example.test",
		"quiz.example.test" + string([]byte{0xff}),
		strings.Repeat("a", 254),
	}
	for _, raw := range badHosts {
		if got := sanitizeHostHeader(raw); got != "" {
			t.Fatalf("sanitizeHostHeader(%q) = %q, want empty", raw, got)
		}
	}

	goodHosts := map[string]string{
		"quiz.example.test":                        "quiz.example.test",
		"quiz.example.test:8443":                   "quiz.example.test:8443",
		"[::1]:8080":                               "[::1]:8080",
		"  quiz.example.test:443 , evil.test:9999": "quiz.example.test:443",
	}
	for in, want := range goodHosts {
		if got := sanitizeHostHeader(in); got != want {
			t.Fatalf("sanitizeHostHeader(%q) = %q, want %q", in, got, want)
		}
	}

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r260",
		ClientSecret: "secret-r260",
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	reqPortOnly := httptest.NewRequest(http.MethodGet, "http://placeholder/start", nil)
	reqPortOnly.Host = ":443"
	reqPortOnly.RemoteAddr = "100.64.0.10:443"
	reqPortOnly.Header.Set("X-Forwarded-Host", "[]:443")
	if got := oauth.redirectURL(reqPortOnly); got != "http://localhost/api/oauth/google/callback" {
		t.Fatalf("redirectURL port-only host = %q, want localhost fallback", got)
	}
}

func TestAuthHardenR260OAuthCallbackRevokeAndTTLBounds(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_700_000_000, 0).UTC()
	var (
		mu             sync.Mutex
		tokenRespJSON  string
		tokenStatus    = http.StatusOK
		userInfoJSON   string
		userInfoStatus = http.StatusOK
		revokedTokens  []string
	)
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tokenStatus)
			_, _ = w.Write([]byte(tokenRespJSON))
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(userInfoStatus)
			_, _ = w.Write([]byte(userInfoJSON))
		case "/revoke":
			_ = r.ParseForm()
			revokedTokens = append(revokedTokens, r.Form.Get("token"))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r260",
		ClientSecret: "secret-r260",
		AuthURL:      "https://accounts.example.test/auth",
		TokenURL:     mockServer.URL + "/token",
		UserInfoURL:  mockServer.URL + "/userinfo",
		RevokeURL:    mockServer.URL + "/revoke",
		RedirectURL:  "https://quiz.example.test/api/oauth/google/callback",
		CookieKey:    []byte("r260-oauth-cookie-key-material-0123"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	startFlow := func() (state, nonce string, stateCookie *http.Cookie) {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start?return_to=/host", nil)
		rec := httptest.NewRecorder()
		oauth.HandleStart(nil).ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("HandleStart status=%d, want 302", rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse start Location: %v", err)
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil {
			t.Fatal("missing oauth state cookie")
		}
		return loc.Query().Get("state"), loc.Query().Get("nonce"), stateCookie
	}

	// Non-Bearer token_type fails closed.
	state, _, sc := startFlow()
	mu.Lock()
	tokenRespJSON = `{"access_token":"tok-r260-dpop","expires_in":300,"token_type":"DPoP"}`
	userInfoJSON = `{"email":"host@example.test","email_verified":true}`
	mu.Unlock()
	cb := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+url.QueryEscape(state)+"&code=abc", nil)
	cb.AddCookie(sc)
	rec := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(rec, cb)
	if !strings.Contains(rec.Header().Get("Location"), "oauth_error=token_exchange_failed") {
		t.Fatalf("expected token_exchange_failed for DPoP, got %q", rec.Header().Get("Location"))
	}

	// Duplicate code query param fails closed.
	state, _, sc = startFlow()
	cbDup := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+url.QueryEscape(state)+"&code=a&code=b", nil)
	cbDup.AddCookie(sc)
	recDup := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recDup, cbDup)
	if !strings.Contains(recDup.Header().Get("Location"), "oauth_error=invalid_code") {
		t.Fatalf("expected invalid_code on duplicate code, got %q", recDup.Header().Get("Location"))
	}

	// ID token nonce mismatch triggers best-effort revocation.
	state, _, sc = startFlow()
	badPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`))
	mu.Lock()
	tokenRespJSON = fmt.Sprintf(`{"access_token":"tok-revoke-nonce","expires_in":300,"token_type":"Bearer","id_token":"h.%s.s"}`, badPayload)
	revokedTokens = nil
	mu.Unlock()
	cbNonce := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+url.QueryEscape(state)+"&code=ok", nil)
	cbNonce.AddCookie(sc)
	recNonce := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recNonce, cbNonce)
	if !strings.Contains(recNonce.Header().Get("Location"), "oauth_error=nonce_mismatch") {
		t.Fatalf("expected nonce_mismatch, got %q", recNonce.Header().Get("Location"))
	}
	mu.Lock()
	if len(revokedTokens) != 1 || revokedTokens[0] != "tok-revoke-nonce" {
		t.Fatalf("expected revoke on nonce mismatch, got %v", revokedTokens)
	}
	mu.Unlock()

	// Unverified email triggers best-effort revocation.
	state, nonce, sc := startFlow()
	goodPayload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"nonce":%q}`, nonce)))
	mu.Lock()
	tokenRespJSON = fmt.Sprintf(`{"access_token":"tok-revoke-unver","expires_in":300,"token_type":"Bearer","id_token":"h.%s.s"}`, goodPayload)
	userInfoJSON = `{"email":"host@example.test","email_verified":false}`
	revokedTokens = nil
	mu.Unlock()
	cbUnver := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+url.QueryEscape(state)+"&code=ok", nil)
	cbUnver.AddCookie(sc)
	recUnver := httptest.NewRecorder()
	oauth.HandleCallback(nil).ServeHTTP(recUnver, cbUnver)
	if !strings.Contains(recUnver.Header().Get("Location"), "oauth_error=userinfo_failed") {
		t.Fatalf("expected userinfo_failed, got %q", recUnver.Header().Get("Location"))
	}
	mu.Lock()
	if len(revokedTokens) != 1 || revokedTokens[0] != "tok-revoke-unver" {
		t.Fatalf("expected revoke on unverified email, got %v", revokedTokens)
	}
	mu.Unlock()

	// TTL clamping bounds: 60 -> 3600, 61 -> 61, maxOAuthSessionTTL+100 -> maxOAuthSessionTTL.
	ttlCases := []struct {
		expiresIn int
		wantMax   int
	}{
		{-5, 3600},
		{60, 3600},
		{61, 61},
		{maxOAuthSessionTTL + 100, maxOAuthSessionTTL},
	}
	for _, tc := range ttlCases {
		state, nonce, sc = startFlow()
		p := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"nonce":%q}`, nonce)))
		mu.Lock()
		tokenRespJSON = fmt.Sprintf(`{"access_token":"tok-ttl-%d","expires_in":%d,"token_type":"Bearer","id_token":"h.%s.s"}`, tc.expiresIn, tc.expiresIn, p)
		userInfoJSON = `{"email":"host@example.test","email_verified":true}`
		mu.Unlock()
		cbTTL := httptest.NewRequest(http.MethodGet, "/api/oauth/google/callback?state="+url.QueryEscape(state)+"&code=ok", nil)
		cbTTL.AddCookie(sc)
		recTTL := httptest.NewRecorder()
		oauth.HandleCallback(nil).ServeHTTP(recTTL, cbTTL)
		var sessCookie *http.Cookie
		for _, c := range recTTL.Result().Cookies() {
			if c.Name == GoogleOAuthCookieName {
				sessCookie = c
			}
		}
		if sessCookie == nil || sessCookie.MaxAge != tc.wantMax {
			t.Fatalf("expires_in=%d: cookie MaxAge=%v, want %d", tc.expiresIn, sessCookie, tc.wantMax)
		}
		if tc.expiresIn == 61 {
			// Disconnect revokes valid cookie and clears it.
			mu.Lock()
			revokedTokens = nil
			mu.Unlock()
			discReq := httptest.NewRequest(http.MethodPost, "/api/oauth/google/disconnect", nil)
			discReq.AddCookie(sessCookie)
			discRec := httptest.NewRecorder()
			oauth.HandleDisconnect().ServeHTTP(discRec, discReq)
			mu.Lock()
			if len(revokedTokens) != 1 || revokedTokens[0] != "tok-ttl-61" {
				t.Fatalf("expected disconnect revoke for tok-ttl-61, got %v", revokedTokens)
			}
			mu.Unlock()
		}
	}
}

func TestAuthHardenR260IAPKeyValidationAndCooldownBoundaries(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	aud := "/projects/123/global/backendServices/456"

	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          aud,
		AdminEmails:       map[string]struct{}{"admin@example.test": {}},
		ProxySharedSecret: []byte("r260-iap-proxy-secret"),
	})
	verifier.now = func() time.Time { return now }
	verifier.keys["k1"] = &priv.PublicKey
	verifier.fetchedAt = now

	// Exact nbf/iat/exp skew edges.
	hdr := `{"alg":"ES256","kid":"k1"}`
	cases := []struct {
		name   string
		header string
		claims string
		want   error
	}{
		{"nbf equals exp", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"nbf":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+100, now.Unix()+100), ErrIAPInvalidToken},
		{"nbf negative", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"nbf":-1,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+100), ErrIAPInvalidToken},
		{"nbf +30 allowed", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"nbf":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+30, now.Unix()+100), nil},
		{"nbf +31 rejected", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"nbf":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+31, now.Unix()+100), ErrIAPInvalidToken},
		{"iat +30 allowed", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix()+30, now.Unix()+100), nil},
		{"iat +31 rejected", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix()+31, now.Unix()+100), ErrIAPInvalidToken},
		{"exp -29 allowed", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix()-100, now.Unix()-29), nil},
		{"exp -30 rejected", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix()-100, now.Unix()-30), ErrIAPInvalidToken},
		{"crit rejected", `{"alg":"ES256","kid":"k1","crit":["exp"]}`, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+60), ErrIAPInvalidToken},
		{"non-canonical header casing", `{"ALG":"ES256","kid":"k1"}`, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+60), ErrIAPInvalidToken},
		{"non-canonical claim casing", hdr, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","EMAIL":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+60), ErrIAPInvalidToken},
		{"alg none rejected", `{"alg":"none","kid":"k1"}`, fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"u1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+60), ErrIAPInvalidToken},
	}
	for _, tc := range cases {
		tok := r260SignES256JWT(t, priv, tc.header, tc.claims)
		_, err := verifier.VerifyToken(context.Background(), tok, now)
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: err=%v, want %v", tc.name, err, tc.want)
		}
	}

	// Exact +-60s proxy attestation skew boundary & strict formatting.
	secret := []byte("r260-proxy-skew-secret")
	jwt := "h.p.s"
	sigNow := SignProxyAssertion(secret, jwt, now)
	if !VerifyProxyAssertion(secret, jwt, sigNow, now.Add(60*time.Second)) {
		t.Fatal("expected +60s skew allowed")
	}
	if VerifyProxyAssertion(secret, jwt, sigNow, now.Add(61*time.Second)) {
		t.Fatal("expected +61s skew rejected")
	}
	if !VerifyProxyAssertion(secret, jwt, sigNow, now.Add(-60*time.Second)) {
		t.Fatal("expected -60s skew allowed")
	}
	if VerifyProxyAssertion(secret, jwt, sigNow, now.Add(-61*time.Second)) {
		t.Fatal("expected -61s skew rejected")
	}
	if VerifyProxyAssertion(secret, jwt, strings.ToUpper(sigNow), now) {
		t.Fatal("expected uppercase hex proxy signature rejected")
	}
	if VerifyProxyAssertion(secret, jwt, "0"+sigNow, now) {
		t.Fatal("expected leading-zero timestamp rejected")
	}
	if SignProxyAssertion(secret, jwt, time.Unix(0, 0)) != "" {
		t.Fatal("expected non-positive timestamp to return empty signature")
	}

	// refreshKeys cancelled context and panic recovery.
	var fetches atomic.Int32
	vPanic := NewIAPVerifier(IAPConfig{JWKURL: "http://127.0.0.1:1/jwks"})
	vPanic.httpClient = &http.Client{Transport: r260RoundTripFunc(func(*http.Request) (*http.Response, error) {
		fetches.Add(1)
		panic("boom")
	})}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := vPanic.refreshKeys(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled refreshKeys err=%v, want context.Canceled", err)
	}
	if fetches.Load() != 0 {
		t.Fatalf("expected 0 fetches on cancelled ctx, got %d", fetches.Load())
	}
	if err := vPanic.refreshKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("expected recovered panic error, got %v", err)
	}
	vPanic.refreshMu.Lock()
	inFlight := vPanic.inFlight
	vPanic.refreshMu.Unlock()
	if inFlight != nil {
		t.Fatal("expected inFlight cleared after panic recovery")
	}
}

type r260RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r260RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAuthHardenR260ConcurrentSignerIAPAndOAuthRace(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Unix(1_700_000_000, 0).UTC()
	aud := "/projects/99/global/backendServices/11"

	var fetchCount atomic.Int32
	jwkBody, err := json.Marshal(map[string]any{
		"keys": []map[string]string{{
			"kid": "k-r260",
			"kty": "EC",
			"crv": "P-256",
			"use": "sig",
			"alg": "ES256",
			"x":   base64.RawURLEncoding.EncodeToString(priv.X.FillBytes(make([]byte, 32))),
			"y":   base64.RawURLEncoding.EncodeToString(priv.Y.FillBytes(make([]byte, 32))),
		}},
	})
	if err != nil {
		t.Fatalf("marshal jwk: %v", err)
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetchCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwkBody)
	}))
	defer jwkSrv.Close()

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    aud,
		AdminEmails: map[string]struct{}{"admin@example.test": {}},
		JWKURL:      jwkSrv.URL,
	})
	verifier.now = func() time.Time { return now }
	validJWT := r260SignES256JWT(
		t,
		priv,
		`{"alg":"ES256","kid":"k-r260"}`,
		fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"s1","email":"admin@example.test","iat":%d,"exp":%d}`, iapIssuer, aud, now.Unix(), now.Unix()+120),
	)

	signer, err := NewSigner("r260-concurrent-signer-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return now }

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "c-r260",
		ClientSecret: "s-r260",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }

	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				hTok := signer.SignHostWithTTL("room", time.Minute)
				if _, _, ok := signer.VerifyAt(hTok, "ROOM", now); !ok {
					t.Errorf("valid host token rejected")
				}
				// Non-ASCII dotless 'i' (U+0131) must not fold into ASCII 'I'.
				if _, _, ok := signer.VerifyAt(signer.SignHost("HI"), "H\u0131", now); ok {
					t.Errorf("non-ASCII room aliasing detected")
				}
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(IAPAssertionHeader, validJWT)
				if _, err := verifier.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("VerifyRequest: %v", err)
				}
				sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
					Email:       "host@example.test",
					AccessToken: fmt.Sprintf("tok-%d-%d", id, i),
					ExpiresAt:   now.Unix() + 120,
				}, oauthAADSession)
				if err != nil {
					t.Errorf("sealJSONWithAAD: %v", err)
					continue
				}
				oReq := httptest.NewRequest(http.MethodGet, "/", nil)
				oReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if _, ok := oauth.ReadSession(oReq); !ok {
					t.Errorf("ReadSession failed for valid sealed cookie")
				}
			}
		}(g)
	}
	wg.Wait()
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected singleflight JWK fetch count 1, got %d", got)
	}
}
