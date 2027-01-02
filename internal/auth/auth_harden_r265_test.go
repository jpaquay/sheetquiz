package auth

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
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

type r265RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r265RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r265SignES256(t *testing.T, priv *ecdsa.PrivateKey, headerJSON, claimsJSON string) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	c := base64.RawURLEncoding.EncodeToString([]byte(claimsJSON))
	msg := h + "." + c
	sum := sha256.Sum256([]byte(msg))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return msg + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r265JWKItem(kid string, pub *ecdsa.PublicKey, use, alg string) map[string]string {
	x := make([]byte, 32)
	y := make([]byte, 32)
	pub.X.FillBytes(x)
	pub.Y.FillBytes(y)
	return map[string]string{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": use,
		"alg": alg,
		"x":   base64.RawURLEncoding.EncodeToString(x),
		"y":   base64.RawURLEncoding.EncodeToString(y),
	}
}

func TestAuthHardenR265SubkeySeparationUnicodeRoomsAndProxySkew(t *testing.T) {
	t.Parallel()

	master := []byte("r265-master-secret-material-32!!")
	labels := []string{
		subkeyLabelSessionHMAC,
		subkeyLabelProxyHMAC,
		subkeyLabelOAuthAESGCM,
		subkeyLabelKeyMaterial,
	}
	seen := make(map[string]string, len(labels))
	for _, lbl := range labels {
		k := DeriveSubkey(master, lbl)
		if len(k) != sha256.Size {
			t.Fatalf("DeriveSubkey(%q) len = %d, want %d", lbl, len(k), sha256.Size)
		}
		hx := hex.EncodeToString(k)
		if prev, dup := seen[hx]; dup {
			t.Fatalf("subkey collision between %q and %q", prev, lbl)
		}
		seen[hx] = lbl
	}

	// Signer room uppercasing uses ASCII-only folding so Unicode lookalikes cannot alias ASCII rooms.
	baseNow := time.Unix(1800000000, 0).UTC()
	signer, err := NewSigner(string(master))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return baseNow }

	tok := signer.SignHostWithTTL("roomis", 10*time.Second)
	if tok == "" {
		t.Fatal("expected valid host token")
	}
	// Exact exp boundary: exp == unixNow rejected; exp == unixNow+1 accepted.
	if _, _, ok := signer.VerifyAt(tok, "ROOMIS", baseNow.Add(10*time.Second)); ok {
		t.Fatal("token at exact exp timestamp must be rejected")
	}
	if role, _, ok := signer.VerifyAt(tok, "ROOMIS", baseNow.Add(9*time.Second)); !ok || role != RoleHost {
		t.Fatalf("token 1s before exp should verify, got ok=%v role=%q", ok, role)
	}
	// Unicode Turkish dotless i (\u0131), long s (\u017f), sharp s (\u00df) must not alias ASCII ROOMIS.
	for _, badRoom := range []string{"room\u0131s", "roomi\u017f", "roomi\u00df"} {
		if _, _, ok := signer.VerifyAt(tok, badRoom, baseNow); ok {
			t.Errorf("Unicode room %q must not alias ROOMIS", badRoom)
		}
	}
	// Uppercase hex MAC and leading zero in exp must be rejected.
	parts := strings.Split(tok, "|")
	upperMAC := parts[0] + "|" + parts[1] + "|" + parts[2] + "|" + strings.ToUpper(parts[3])
	if _, _, ok := signer.VerifyAt(upperMAC, "ROOMIS", baseNow); ok {
		t.Fatal("uppercase hex MAC must be rejected")
	}

	// Proxy attestation exact skew boundary +-60s and subkey isolation.
	jwt := "hdr.pay.sig"
	sig := SignProxyAssertion(master, jwt, baseNow)
	if sig == "" {
		t.Fatal("expected non-empty proxy assertion")
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"exact -60s", baseNow.Add(-60 * time.Second), true},
		{"exact +60s", baseNow.Add(60 * time.Second), true},
		{"-61s rejected", baseNow.Add(-61 * time.Second), false},
		{"+61s rejected", baseNow.Add(61 * time.Second), false},
		{"zero epoch rejected", time.Unix(0, 0), false},
	} {
		if got := VerifyProxyAssertion(master, jwt, sig, tc.at); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if VerifyProxyAssertion(master, jwt, "0"+sig, baseNow) {
		t.Fatal("leading zero in proxy timestamp must be rejected")
	}
	if SignProxyAssertion(master, jwt, time.Unix(0, 0)) != "" {
		t.Fatal("non-positive timestamp must produce empty proxy assertion")
	}

	// IsTrustedProxyAddr boundaries (no RFC1918 LAN literals needed).
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8080", true},
		{"::1", true},
		{"::ffff:127.0.0.1", true},
		{"100.63.255.255:443", false},
		{"100.64.0.0:443", true},
		{"100.127.255.255:443", true},
		{"100.128.0.0:443", false},
		{"::ffff:100.64.0.1", true},
		{"169.254.169.254:80", true},
		{"fe80::1", true},
		{"198.51.100.10:443", false},
		{"::ffff:198.51.100.10", false},
		{"proxy.example.test:443", false},
	} {
		if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
			t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestAuthHardenR265StrictJSONAndIAPRefreshPanicCooldownEdges(t *testing.T) {
	t.Parallel()

	// decodeStrictJSONObject rejects invalid UTF-8, non-object roots, duplicate keys, non-canonical casing, and trailing tokens.
	var dst map[string]any
	for _, bad := range [][]byte{
		{0xff, 0xfe},
		[]byte(`["a"]`),
		[]byte(`{"email":"a@example.test","email":"b@example.test"}`),
		[]byte(`{"Email":"a@example.test"}`),
		[]byte(`{"email":"a@example.test"} trailing`),
	} {
		if err := decodeStrictJSONObject(bad, []string{"email"}, &dst); err == nil {
			t.Errorf("decodeStrictJSONObject(%q) succeeded, want error", string(bad))
		}
	}
	if err := decodeStrictJSONObject([]byte(`{"email":"a@example.test"}`), []string{"email"}, &dst); err != nil {
		t.Fatalf("expected valid object, got %v", err)
	}

	// Overflow guards around math.MinInt64 and math.MaxInt64.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64, 30) {
		t.Fatal("expected overflow guard on isExpiredWithSkew near MinInt64")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64, 30) {
		t.Fatal("expected overflow guard on isFutureWithSkew near MaxInt64")
	}

	// IAP JWK parsing: identical duplicate kid accepted, conflicting duplicate kid dropped, wrong use/alg ignored.
	privA, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey A: %v", err)
	}
	privB, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey B: %v", err)
	}
	now := time.Unix(1800001000, 0).UTC()
	var mode atomic.Int32
	var hits atomic.Int32

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    " , aud-one , aud-two , ",
		AdminEmails: ParseAdminEmails("Admin@Example.Test"),
		JWKURL:      "https://jwks.example.test/keys",
	})
	verifier.now = func() time.Time { return now }
	verifier.httpClient = &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse },
		Transport: r265RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			switch mode.Load() {
			case 0:
				body, _ := json.Marshal(map[string]any{
					"keys": []map[string]string{
						r265JWKItem("dup-same", &privA.PublicKey, "sig", "ES256"),
						r265JWKItem("dup-same", &privA.PublicKey, "sig", "ES256"),
						r265JWKItem("dup-conflict", &privA.PublicKey, "sig", "ES256"),
						r265JWKItem("dup-conflict", &privB.PublicKey, "sig", "ES256"),
						r265JWKItem("wrong-use", &privB.PublicKey, "enc", "ES256"),
						r265JWKItem("wrong-alg", &privB.PublicKey, "sig", "RS256"),
					},
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(bytes.NewReader(body)),
				}, nil
			case 1:
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": {"https://evil.example.test/keys"}},
					Body:       io.NopCloser(strings.NewReader("")),
				}, nil
			default:
				panic("simulated transport panic")
			}
		}),
	}

	makeClaims := func(aud, email string, iat, nbf, exp int64) string {
		b, _ := json.Marshal(map[string]any{
			"iss":   iapIssuer,
			"aud":   aud,
			"sub":   "sub-1",
			"email": email,
			"iat":   iat,
			"nbf":   nbf,
			"exp":   exp,
		})
		return string(b)
	}

	// Valid token with identical dup kid and allowed audience with blank segments.
	tokOK := r265SignES256(t, privA, `{"alg":"ES256","kid":"dup-same"}`, makeClaims("aud-two", " admin@example.test ", now.Unix()-10, 0, now.Unix()+60))
	ident, err := verifier.VerifyToken(context.Background(), tokOK, now)
	if err != nil || !ident.IsAdmin || ident.Email != "admin@example.test" {
		t.Fatalf("VerifyToken(dup-same) = (%+v, %v)", ident, err)
	}

	// Conflicting dup kid, wrong-use, and wrong-alg must fail closed as ErrIAPUnknownKey.
	for _, kid := range []string{"dup-conflict", "wrong-use", "wrong-alg"} {
		tok := r265SignES256(t, privB, `{"alg":"ES256","kid":"`+kid+`"}`, makeClaims("aud-one", "admin@example.test", now.Unix()-10, 0, now.Unix()+60))
		if _, err := verifier.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPUnknownKey) {
			t.Errorf("kid=%s: err=%v, want ErrIAPUnknownKey", kid, err)
		}
	}

	// Non-empty crit header, exp <= iat, negative nbf, and nbf >= exp rejected.
	tokCrit := r265SignES256(t, privA, `{"alg":"ES256","kid":"dup-same","crit":["exp"]}`, makeClaims("aud-one", "admin@example.test", now.Unix()-10, 0, now.Unix()+60))
	if _, err := verifier.VerifyToken(context.Background(), tokCrit, now); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("crit header err=%v, want ErrIAPInvalidToken", err)
	}
	for _, badClaims := range []string{
		makeClaims("aud-one", "admin@example.test", now.Unix(), 0, now.Unix()),
		makeClaims("aud-one", "admin@example.test", now.Unix()-10, -1, now.Unix()+60),
		makeClaims("aud-one", "admin@example.test", now.Unix()-10, now.Unix()+60, now.Unix()+60),
		makeClaims("aud-one", "bad\t@example.test", now.Unix()-10, 0, now.Unix()+60),
	} {
		tok := r265SignES256(t, privA, `{"alg":"ES256","kid":"dup-same"}`, badClaims)
		if _, err := verifier.VerifyToken(context.Background(), tok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Errorf("bad claims %s: err=%v, want ErrIAPInvalidToken", badClaims, err)
		}
	}

	// Verify canceled context returns ctx.Err() without hitting server when uncached.
	vPanic := NewIAPVerifier(IAPConfig{Required: true, Audience: "a", JWKURL: "https://jwks.example.test/p"})
	vPanic.httpClient = &http.Client{
		Transport: r265RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			panic("boom-jwk")
		}),
	}
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if err := vPanic.refreshKeys(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled refreshKeys err=%v, want context.Canceled", err)
	}
	// Transport panic is recovered and surfaced as error without deadlock.
	if err := vPanic.refreshKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("panic refreshKeys err=%v, want recovered panic error", err)
	}

	// Verify redirect JWK response fails closed on a fresh verifier.
	mode.Store(1)
	vRedir := NewIAPVerifier(IAPConfig{Required: true, Audience: "a", JWKURL: "https://jwks.example.test/r"})
	vRedir.httpClient = verifier.httpClient
	if err := vRedir.refreshKeys(context.Background()); err == nil {
		t.Fatal("redirect JWK response must fail closed")
	}

	// Cooldown suppresses repeated unknown-kid refreshes after successful fetch.
	beforeHits := hits.Load()
	_ = verifier.refreshKeys(context.Background())
	if hits.Load() != beforeHits {
		t.Fatalf("expected cooldown to suppress refresh, hits delta=%d", hits.Load()-beforeHits)
	}
}

func TestAuthHardenR265OAuthAADReplayNonceMismatchAndTTLBorders(t *testing.T) {
	t.Parallel()

	now := time.Unix(1800002000, 0).UTC()
	var revokedTokens []string
	var revokeMu sync.Mutex
	var tokenRespBody string
	var userInfoVerified bool

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, tokenRespBody)
		case "/userinfo":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"email":          "host@example.test",
				"email_verified": userInfoVerified,
			})
		case "/revoke":
			_ = r.ParseForm()
			revokeMu.Lock()
			revokedTokens = append(revokedTokens, r.FormValue("token"))
			revokeMu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:      "r265-cid",
		ClientSecret:  "r265-csec",
		PublicBaseURL: "https://quiz.example.test",
		AuthURL:       oauthSrv.URL + "/auth",
		TokenURL:      oauthSrv.URL + "/token",
		UserInfoURL:   oauthSrv.URL + "/userinfo",
		RevokeURL:     oauthSrv.URL + "/revoke",
		CookieKey:     []byte("r265-oauth-key-material-32bytes!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }

	// Cross-AAD replay: sealed state cannot decrypt as session and vice versa.
	sealedState, err := g.sealJSONWithAAD(oauthStatePayload{State: "s1", CodeVerifier: "v1", ExpiresAt: now.Unix() + 60}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}
	var sessOut GoogleOAuthSession
	if err := g.openJSONWithAAD(sealedState, &sessOut, oauthAADSession); err == nil {
		t.Fatal("cross-AAD replay (state -> session) must fail")
	}

	// ReadSession boundary: expiresAt == unixNow+30 rejected, +31 accepted.
	for _, tc := range []struct {
		name string
		sess GoogleOAuthSession
		want bool
	}{
		{"exp at +30 rejected", GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok1", ExpiresAt: now.Unix() + 30}, false},
		{"exp at +31 accepted", GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok1", ExpiresAt: now.Unix() + 31}, true},
		{"double at email rejected", GoogleOAuthSession{Email: "a@b@example.test", AccessToken: "tok1", ExpiresAt: now.Unix() + 600}, false},
		{"space in token rejected", GoogleOAuthSession{Email: "a@example.test", AccessToken: "tok 1", ExpiresAt: now.Unix() + 600}, false},
	} {
		val, _ := g.sealJSONWithAAD(tc.sess, oauthAADSession)
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/auth/me", nil)
		req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: val})
		if _, ok := g.ReadSession(req); ok != tc.want {
			t.Errorf("%s: ok=%v, want %v", tc.name, ok, tc.want)
		}
	}

	// HandleStart verifies PKCE S256 challenge matches sealed verifier and return_to sanitization.
	startRec := httptest.NewRecorder()
	startReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/start?return_to=https://evil.example.test", nil)
	g.HandleStart(nil).ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusFound {
		t.Fatalf("HandleStart status=%d, want 302", startRec.Code)
	}
	var stateCookie *http.Cookie
	for _, c := range startRec.Result().Cookies() {
		if c.Name == oauthStateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("missing oauth state cookie")
	}
	var st oauthStatePayload
	if err := g.openJSONWithAAD(stateCookie.Value, &st, oauthAADState); err != nil {
		t.Fatalf("open state cookie: %v", err)
	}
	if st.ReturnTo != "/" {
		t.Fatalf("sanitized return_to = %q, want /", st.ReturnTo)
	}
	locURL, _ := url.Parse(startRec.Header().Get("Location"))
	sum := sha256.Sum256([]byte(st.CodeVerifier))
	if got := locURL.Query().Get("code_challenge"); got != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatalf("PKCE code_challenge mismatch")
	}

	// Duplicate state and duplicate code query params fail closed.
	cbDupState := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state="+st.State+"&state=other&code=abc", nil)
	cbDupState.AddCookie(stateCookie)
	recDupState := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recDupState, cbDupState)
	if !strings.Contains(recDupState.Header().Get("Location"), "oauth_error=state_mismatch") {
		t.Fatalf("dup state location=%q", recDupState.Header().Get("Location"))
	}

	cbDupCode := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state="+st.State+"&code=a&code=b", nil)
	cbDupCode.AddCookie(stateCookie)
	recDupCode := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recDupCode, cbDupCode)
	if !strings.Contains(recDupCode.Header().Get("Location"), "oauth_error=invalid_code") {
		t.Fatalf("dup code location=%q", recDupCode.Header().Get("Location"))
	}

	// Nonce mismatch triggers best-effort token revocation.
	badIDPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"wrong-nonce"}`))
	badIDTok := "hdr." + badIDPayload + ".sig"
	tokJSON, _ := json.Marshal(map[string]any{
		"access_token": "tok-to-revoke-nonce",
		"expires_in":   10,
		"token_type":   "Bearer",
		"id_token":     badIDTok,
	})
	tokenRespBody = string(tokJSON)
	userInfoVerified = true

	cbNonce := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state="+st.State+"&code=good", nil)
	cbNonce.AddCookie(stateCookie)
	recNonce := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recNonce, cbNonce)
	if !strings.Contains(recNonce.Header().Get("Location"), "oauth_error=nonce_mismatch") {
		t.Fatalf("nonce mismatch location=%q", recNonce.Header().Get("Location"))
	}

	// Unverified email triggers best-effort token revocation.
	goodIDPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"` + st.Nonce + `"}`))
	tokJSON2, _ := json.Marshal(map[string]any{
		"access_token": "tok-to-revoke-unverified",
		"expires_in":   100000,
		"token_type":   "Bearer",
		"id_token":     "hdr." + goodIDPayload + ".sig",
	})
	tokenRespBody = string(tokJSON2)
	userInfoVerified = false

	cbUnv := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/api/oauth/google/callback?state="+st.State+"&code=good", nil)
	cbUnv.AddCookie(stateCookie)
	recUnv := httptest.NewRecorder()
	g.HandleCallback(nil).ServeHTTP(recUnv, cbUnv)
	if !strings.Contains(recUnv.Header().Get("Location"), "oauth_error=userinfo_failed") {
		t.Fatalf("unverified email location=%q", recUnv.Header().Get("Location"))
	}

	revokeMu.Lock()
	gotRevoked := strings.Join(revokedTokens, ",")
	revokeMu.Unlock()
	if !strings.Contains(gotRevoked, "tok-to-revoke-nonce") || !strings.Contains(gotRevoked, "tok-to-revoke-unverified") {
		t.Fatalf("expected both tokens revoked, got %q", gotRevoked)
	}

	// sanitizeOAuthError drops unsafe chars and overly long strings.
	if got := sanitizeOAuthError("bad value!"); got != "oauth_error" {
		t.Fatalf("sanitizeOAuthError(unsafe) = %q", got)
	}
	if got := sanitizeOAuthError(strings.Repeat("x", 65)); got != "oauth_error" {
		t.Fatalf("sanitizeOAuthError(long) = %q", got)
	}
	if got := sanitizeOAuthError("access_denied"); got != "access_denied" {
		t.Fatalf("sanitizeOAuthError(valid) = %q", got)
	}
}

func TestAuthHardenR265ConcurrentSignerIAPAndOAuthDisconnectRace(t *testing.T) {
	t.Parallel()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Now().UTC()
	var fetchCount atomic.Int32
	body, _ := json.Marshal(map[string]any{
		"keys": []map[string]string{r265JWKItem("k-race", &priv.PublicKey, "sig", "ES256")},
	})

	verifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "aud-race",
		AdminEmails: ParseAdminEmails("admin@example.test"),
		JWKURL:      "https://jwks.example.test/race",
	})
	verifier.httpClient = &http.Client{
		Transport: r265RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			fetchCount.Add(1)
			time.Sleep(5 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}
	claims, _ := json.Marshal(map[string]any{
		"iss": iapIssuer, "aud": "aud-race", "sub": "s", "email": "admin@example.test",
		"iat": now.Unix() - 5, "exp": now.Unix() + 120,
	})
	jwt := r265SignES256(t, priv, `{"alg":"ES256","kid":"k-race"}`, string(claims))

	signer, err := NewSigner("r265-concurrent-signer-secret!!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid",
		ClientSecret: "csec",
		RevokeURL:    "",
		CookieKey:    signer.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	sessCookieVal, _ := g.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "tok-race",
		ExpiresAt:   now.Unix() + 600,
	}, oauthAADSession)

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := verifier.VerifyToken(context.Background(), jwt, now); err != nil {
				t.Errorf("concurrent VerifyToken: %v", err)
			}
			tok := signer.SignPlayer("RACE26", "p1")
			if role, pid, ok := signer.Verify(tok, "RACE26"); !ok || role != RolePlayer || pid != "p1" {
				t.Errorf("concurrent signer verify failed: %q %q %v", role, pid, ok)
			}
			req := httptest.NewRequest(http.MethodPost, "https://quiz.example.test/api/oauth/google/disconnect", nil)
			req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sessCookieVal})
			rec := httptest.NewRecorder()
			g.HandleDisconnect().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("disconnect status=%d", rec.Code)
			}
		}()
	}
	wg.Wait()
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected singleflight JWK fetch count=1, got %d", got)
	}
}
