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

type r242RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r242RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r242SignES256JWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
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
		t.Fatalf("ecdsa sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r242JWKPayload(kid string, pub *ecdsa.PublicKey) map[string]any {
	xb := make([]byte, 32)
	yb := make([]byte, 32)
	pub.X.FillBytes(xb)
	pub.Y.FillBytes(yb)
	return map[string]any{
		"kid": kid,
		"kty": "EC",
		"crv": "P-256",
		"use": "sig",
		"alg": "ES256",
		"x":   base64.RawURLEncoding.EncodeToString(xb),
		"y":   base64.RawURLEncoding.EncodeToString(yb),
	}
}

func TestAuthHardenR242SignerBoundariesAndUnicode(t *testing.T) {
	// Nil signer must fail closed without panicking.
	var nilSigner *Signer
	if nilSigner.SignHost("ROOM242") != "" || nilSigner.SignHostWithTTL("ROOM242", time.Minute) != "" {
		t.Fatalf("expected nil signer host methods to return empty")
	}
	if nilSigner.SignPlayer("ROOM242", "p1") != "" || nilSigner.SignPlayerWithTTL("ROOM242", "p1", time.Minute) != "" {
		t.Fatalf("expected nil signer player methods to return empty")
	}
	if nilSigner.KeyMaterial() != nil {
		t.Fatalf("expected nil signer KeyMaterial to be nil")
	}
	if _, _, ok := nilSigner.Verify("h|ROOM242|9999999999|abc", "ROOM242"); ok {
		t.Fatalf("expected nil signer Verify to reject")
	}
	if _, _, ok := nilSigner.VerifyAt("h|ROOM242|9999999999|abc", "ROOM242", time.Now()); ok {
		t.Fatalf("expected nil signer VerifyAt to reject")
	}

	baseTime := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	signer, err := NewSigner("r242-deterministic-signer-key-material!!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	signer.now = func() time.Time { return baseTime }

	// Zero and negative TTL default to DefaultSessionTTL.
	tokDefault := signer.SignHostWithTTL("rm242", 0)
	if tokDefault == "" {
		t.Fatalf("expected non-empty host token for zero ttl")
	}
	if role, pid, ok := signer.VerifyAt(tokDefault, "RM242", baseTime.Add(DefaultSessionTTL-time.Second)); !ok || role != RoleHost || pid != "" {
		t.Fatalf("expected token valid 1s before default TTL expiry: ok=%v role=%q pid=%q", ok, role, pid)
	}
	if _, _, ok := signer.VerifyAt(tokDefault, "RM242", baseTime.Add(DefaultSessionTTL)); ok {
		t.Fatalf("expected token expired exactly at default TTL boundary")
	}

	tokNeg := signer.SignPlayerWithTTL("rm242", "player-242", -5*time.Minute)
	if role, pid, ok := signer.VerifyAt(tokNeg, "RM242", baseTime.Add(DefaultSessionTTL-time.Second)); !ok || role != RolePlayer || pid != "player-242" {
		t.Fatalf("expected negative TTL player token to fall back to default TTL")
	}

	// Exact exp boundary: unixNow == exp-1 passes, unixNow == exp fails.
	shortTok := signer.SignHostWithTTL("RM242", 10*time.Second)
	if _, _, ok := signer.VerifyAt(shortTok, "RM242", baseTime.Add(9*time.Second)); !ok {
		t.Fatalf("expected token valid at exp-1")
	}
	if _, _, ok := signer.VerifyAt(shortTok, "RM242", baseTime.Add(10*time.Second)); ok {
		t.Fatalf("expected token rejected at exp")
	}

	// Reject leading-zero exp and uppercase hex MAC even when signed correctly.
	expStr := "0" + strconv.FormatInt(baseTime.Add(time.Minute).Unix(), 10)
	leadZeroPayload := "h|RM242|" + expStr
	leadZeroTok := leadZeroPayload + "|" + signer.macHex(leadZeroPayload)
	if _, _, ok := signer.VerifyAt(leadZeroTok, "RM242", baseTime); ok {
		t.Fatalf("expected leading-zero exp token rejected")
	}
	parts := strings.Split(shortTok, "|")
	upperMACTok := strings.Join([]string{parts[0], parts[1], parts[2], strings.ToUpper(parts[3])}, "|")
	if _, _, ok := signer.VerifyAt(upperMACTok, "RM242", baseTime); ok {
		t.Fatalf("expected uppercase MAC hex token rejected")
	}

	// Reject oversized tokens and invalid token characters.
	if signer.SignPlayer("RM242", strings.Repeat("p", maxSessionTokenLen)) != "" {
		t.Fatalf("expected oversized player token rejected")
	}
	for _, bad := range []string{"a|b", "a\nb", "a\x00b", "a\u200bb", "a b", string([]byte{0xff, 0xfe})} {
		if signer.SignPlayer("RM242", bad) != "" {
			t.Fatalf("expected invalid playerID %q rejected", bad)
		}
		if signer.SignHost(bad) != "" {
			t.Fatalf("expected invalid roomCode %q rejected", bad)
		}
	}

	// Unicode fold-aliasing must not collapse non-ASCII runes to ASCII letters.
	if asciiToUpper("r\u0131\u017f\u00df") != "R\u0131\u017f\u00df" {
		t.Fatalf("asciiToUpper folded non-ASCII rune")
	}
	if asciiToLower("K\u212a") != "k\u212a" {
		t.Fatalf("asciiToLower folded Kelvin sign")
	}
	if _, _, ok := signer.VerifyAt(shortTok, "RM242\u200b", baseTime); ok {
		t.Fatalf("expected room with Cf rune rejected")
	}
	verifier := NewIAPVerifier(IAPConfig{
		AdminEmails: ParseAdminEmails("admin@example.com, operator@example.com"),
	})
	if verifier.IsAllowedEmail("\u212admin@example.com") {
		t.Fatalf("expected non-ASCII Kelvin alias rejected")
	}
	if !verifier.IsAllowedEmail("ADMIN@EXAMPLE.COM") {
		t.Fatalf("expected ASCII uppercase email accepted")
	}

	// Domain separation across all derived subkey labels.
	km := signer.KeyMaterial()
	k1 := DeriveSubkey(km, subkeyLabelSessionHMAC)
	k2 := DeriveSubkey(km, subkeyLabelProxyHMAC)
	k3 := DeriveSubkey(km, subkeyLabelOAuthAESGCM)
	if bytes.Equal(k1, k2) || bytes.Equal(k1, k3) || bytes.Equal(k2, k3) {
		t.Fatalf("expected distinct subkeys per HKDF label")
	}

	// Concurrent sign/verify stress under -race.
	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := "RACE" + strconv.Itoa(id)
			pid := "user-" + strconv.Itoa(id)
			for i := 0; i < 40; i++ {
				ht := signer.SignHostWithTTL(room, 2*time.Minute)
				if r, p, ok := signer.VerifyAt(ht, room, baseTime.Add(time.Minute)); !ok || r != RoleHost || p != "" {
					t.Errorf("worker %d iter %d host verify failed", id, i)
				}
				pt := signer.SignPlayerWithTTL(room, pid, 2*time.Minute)
				if r, p, ok := signer.VerifyAt(pt, room, baseTime.Add(time.Minute)); !ok || r != RolePlayer || p != pid {
					t.Errorf("worker %d iter %d player verify failed", id, i)
				}
				if _, _, ok := signer.VerifyAt(pt, "OTHER", baseTime); ok {
					t.Errorf("worker %d iter %d cross-room token accepted", id, i)
				}
			}
		}(w)
	}
	wg.Wait()
}

func TestAuthHardenR242IAPSingleflightAndProxyAttestation(t *testing.T) {
	keyValid, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey valid: %v", err)
	}
	keyDupA, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey dupA: %v", err)
	}
	keyDupB, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey dupB: %v", err)
	}

	var mu sync.Mutex
	nowTime := time.Date(2027, 2, 1, 9, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return nowTime
	}
	setNow := func(ts time.Time) {
		mu.Lock()
		nowTime = ts
		mu.Unlock()
	}

	var fetchCount atomic.Int32
	var shouldPanic atomic.Bool
	var returnError atomic.Bool
	fetchStarted := make(chan struct{}, 1)
	releaseFetch := make(chan struct{})

	jwksBody, err := json.Marshal(map[string]any{
		"keys": []any{
			r242JWKPayload("kid-same", &keyValid.PublicKey),
			r242JWKPayload("kid-same", &keyValid.PublicKey), // identical duplicate kept
			r242JWKPayload("kid-ambig", &keyDupA.PublicKey),
			r242JWKPayload("kid-ambig", &keyDupB.PublicKey), // conflicting duplicate dropped
		},
	})
	if err != nil {
		t.Fatalf("marshal jwks: %v", err)
	}

	proxySecret := []byte("r242-proxy-shared-secret-32bytes!")
	aud := "/projects/242000/global/backendServices/242"
	verifier := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          aud,
		AdminEmails:       ParseAdminEmails("admin@example.com"),
		JWKURL:            "https://jwk.invalid/keys",
		ProxySharedSecret: proxySecret,
	})
	verifier.now = getNow
	verifier.httpClient = &http.Client{
		Transport: r242RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			fetchCount.Add(1)
			if shouldPanic.Load() {
				panic("simulated jwk transport panic")
			}
			if returnError.Load() {
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Body:       io.NopCloser(strings.NewReader("boom")),
					Header:     make(http.Header),
				}, nil
			}
			select {
			case fetchStarted <- struct{}{}:
			default:
			}
			<-releaseFetch
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(bytes.NewReader(jwksBody)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	goodToken := r242SignES256JWT(t, keyValid,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   aud,
			"sub":   "accounts.google.com:242",
			"email": "admin@example.com",
			"iat":   nowTime.Unix() - 10,
			"exp":   nowTime.Unix() + 600,
		},
	)

	// Singleflight coalescing: one caller cancels mid-flight, others still succeed via WithoutCancel.
	const callers = 16
	cancelCtx, cancel := context.WithCancel(context.Background())
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx == 0 {
				ctx = cancelCtx
			}
			_, err := verifier.VerifyToken(ctx, goodToken, getNow())
			errs[idx] = err
		}(i)
	}
	<-fetchStarted
	cancel()
	// Wait briefly so the canceled caller exits its select before unblocking fetch.
	time.Sleep(15 * time.Millisecond)
	close(releaseFetch)
	wg.Wait()

	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 coalesced JWK fetch, got %d", got)
	}
	if !errors.Is(errs[0], context.Canceled) {
		// Caller 0 may have won the singleflight leader slot and succeeded via WithoutCancel,
		// so accept either Canceled or nil.
		if errs[0] != nil {
			t.Fatalf("caller 0 unexpected error: %v", errs[0])
		}
	}
	for i := 1; i < callers; i++ {
		if errs[i] != nil {
			t.Fatalf("caller %d failed: %v", i, errs[i])
		}
	}

	// Ambiguous kid must be dropped and rejected with ErrIAPUnknownKey.
	ambigToken := r242SignES256JWT(t, keyDupA,
		map[string]any{"alg": "ES256", "kid": "kid-ambig"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   aud,
			"sub":   "accounts.google.com:242",
			"email": "admin@example.com",
			"iat":   nowTime.Unix() - 10,
			"exp":   nowTime.Unix() + 600,
		},
	)
	if _, err := verifier.VerifyToken(context.Background(), ambigToken, getNow()); !errors.Is(err, ErrIAPUnknownKey) {
		t.Fatalf("expected ErrIAPUnknownKey for ambiguous kid, got %v", err)
	}
	// Cooldown prevents refetch storms on repeated unknown kids.
	if got := fetchCount.Load(); got != 1 {
		t.Fatalf("expected cooldown to suppress refetch, fetchCount=%d", got)
	}

	// After cache TTL expires, transient upstream error falls back to cached key.
	returnError.Store(true)
	setNow(nowTime.Add(jwkCacheTTL + 2*time.Minute))
	freshToken := r242SignES256JWT(t, keyValid,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   aud,
			"sub":   "accounts.google.com:242",
			"email": "admin@example.com",
			"iat":   getNow().Unix() - 5,
			"exp":   getNow().Unix() + 600,
		},
	)
	if ident, err := verifier.VerifyToken(context.Background(), freshToken, getNow()); err != nil || !ident.IsAdmin {
		t.Fatalf("expected cached key fallback on transient error, got ident=%+v err=%v", ident, err)
	}
	if fetchCount.Load() != 2 {
		t.Fatalf("expected 1 refresh attempt after TTL expiry, got %d", fetchCount.Load())
	}

	// Panic inside RoundTripper is recovered cleanly by refreshKeys on a fresh verifier.
	panicVerifier := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    aud,
		AdminEmails: ParseAdminEmails("admin@example.com"),
		JWKURL:      "https://jwk.invalid/panic",
	})
	shouldPanic.Store(true)
	panicVerifier.httpClient = verifier.httpClient
	if _, err := panicVerifier.VerifyToken(context.Background(), freshToken, getNow()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("expected recovered panic error, got %v", err)
	}

	// Claim validation edges: crit, nbf skew (+30 ok, +31 fail), duplicate key, non-canonical key.
	nbfOK := r242SignES256JWT(t, keyValid,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{
			"iss": iapIssuer, "aud": aud, "sub": "s", "email": "admin@example.com",
			"iat": getNow().Unix() - 10, "nbf": getNow().Unix() + 30, "exp": getNow().Unix() + 600,
		},
	)
	if _, err := verifier.VerifyToken(context.Background(), nbfOK, getNow()); err != nil {
		t.Fatalf("expected nbf=+30s accepted, got %v", err)
	}
	nbfBad := r242SignES256JWT(t, keyValid,
		map[string]any{"alg": "ES256", "kid": "kid-same"},
		map[string]any{
			"iss": iapIssuer, "aud": aud, "sub": "s", "email": "admin@example.com",
			"iat": getNow().Unix() - 10, "nbf": getNow().Unix() + 31, "exp": getNow().Unix() + 600,
		},
	)
	if _, err := verifier.VerifyToken(context.Background(), nbfBad, getNow()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected nbf=+31s rejected, got %v", err)
	}
	critBad := r242SignES256JWT(t, keyValid,
		map[string]any{"alg": "ES256", "kid": "kid-same", "crit": []string{"exp"}},
		map[string]any{
			"iss": iapIssuer, "aud": aud, "sub": "s", "email": "admin@example.com",
			"iat": getNow().Unix() - 10, "exp": getNow().Unix() + 600,
		},
	)
	if _, err := verifier.VerifyToken(context.Background(), critBad, getNow()); !errors.Is(err, ErrIAPInvalidToken) {
		t.Fatalf("expected non-empty crit rejected, got %v", err)
	}

	// Proxy attestation skew bounds (+60 / -60 accepted, +61 / -61 rejected).
	ref := getNow()
	sigNow := SignProxyAssertion(proxySecret, freshToken, ref)
	if !VerifyProxyAssertion(proxySecret, freshToken, sigNow, ref.Add(60*time.Second)) {
		t.Fatalf("expected +60s skew accepted")
	}
	if !VerifyProxyAssertion(proxySecret, freshToken, sigNow, ref.Add(-60*time.Second)) {
		t.Fatalf("expected -60s skew accepted")
	}
	if VerifyProxyAssertion(proxySecret, freshToken, sigNow, ref.Add(61*time.Second)) {
		t.Fatalf("expected +61s skew rejected")
	}
	if VerifyProxyAssertion(proxySecret, freshToken, sigNow, ref.Add(-61*time.Second)) {
		t.Fatalf("expected -61s skew rejected")
	}
	if VerifyProxyAssertion(proxySecret, freshToken, "0"+sigNow, ref) {
		t.Fatalf("expected leading-zero proxy timestamp rejected")
	}
	dotIdx := strings.IndexByte(sigNow, '.')
	if VerifyProxyAssertion(proxySecret, freshToken, sigNow[:dotIdx+1]+strings.ToUpper(sigNow[dotIdx+1:]), ref) {
		t.Fatalf("expected uppercase proxy HMAC rejected")
	}

	// Duplicate proxy headers must fail closed with ErrIAPInvalidProxyAuth.
	reqDup := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/auth/me", nil)
	reqDup.Header.Add(ProxyIAPAssertionHeader, freshToken)
	reqDup.Header.Add(ProxyIAPAssertionHeader, freshToken)
	reqDup.Header.Set(ProxyAuthHeader, sigNow)
	if _, err := verifier.VerifyRequest(context.Background(), reqDup); !errors.Is(err, ErrIAPInvalidProxyAuth) {
		t.Fatalf("expected ErrIAPInvalidProxyAuth on duplicate proxy JWT header, got %v", err)
	}

	// Valid proxy attestation succeeds through VerifyRequest.
	reqOK := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/auth/me", nil)
	reqOK.Header.Set(ProxyIAPAssertionHeader, freshToken)
	reqOK.Header.Set(ProxyAuthHeader, sigNow)
	if ident, err := verifier.VerifyRequest(context.Background(), reqOK); err != nil || ident.Email != "admin@example.com" {
		t.Fatalf("expected valid proxy request accepted, got ident=%+v err=%v", ident, err)
	}

	// Overflow-safe skew helpers.
	if isExpiredWithSkew(math.MinInt64, math.MinInt64, 30) {
		t.Fatalf("expected overflow-safe isExpiredWithSkew false at MinInt64")
	}
	if isFutureWithSkew(math.MaxInt64, math.MaxInt64, 30) {
		t.Fatalf("expected overflow-safe isFutureWithSkew false at MaxInt64")
	}
}

func TestAuthHardenR242GoogleOAuthPKCEAndNonceEdges(t *testing.T) {
	now := time.Date(2027, 3, 1, 10, 0, 0, 0, time.UTC)
	var revokeCount atomic.Int32
	var mu sync.Mutex
	idTokenNonceOverride := ""

	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "dummy-oauth-client-r242",
		ClientSecret: "dummy-oauth-secret-r242",
		RedirectURL:  "https://quiz.example.com/api/oauth/google/callback",
		AuthURL:      "https://auth.invalid/v2/auth",
		TokenURL:     "https://token.invalid/token",
		UserInfoURL:  "https://userinfo.invalid/userinfo",
		RevokeURL:    "https://revoke.invalid/revoke",
		CookieKey:    []byte("r242-oauth-cookie-key-32-bytes!!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	oauth.now = func() time.Time { return now }
	oauth.httpClient = &http.Client{
		Transport: r242RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "token.invalid":
				mu.Lock()
				nonce := idTokenNonceOverride
				mu.Unlock()
				if nonce == "" {
					_ = r.ParseForm()
					nonce = "missing"
				}
				claimsJSON, _ := json.Marshal(map[string]any{"nonce": nonce})
				fakeID := "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(claimsJSON) + ".sig"
				body, _ := json.Marshal(map[string]any{
					"access_token": "tok-r242-dummy-value",
					"expires_in":   1800,
					"token_type":   "Bearer",
					"id_token":     fakeID,
				})
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			case "userinfo.invalid":
				body := `{"email":"host@example.com","email_verified":true}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(body)),
					Header:     make(http.Header),
				}, nil
			case "revoke.invalid":
				revokeCount.Add(1)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("")),
					Header:     make(http.Header),
				}, nil
			default:
				return nil, errors.New("unexpected host: " + r.URL.Host)
			}
		}),
	}

	startHandler := oauth.HandleStart(nil)
	cbHandler := oauth.HandleCallback(nil)
	discHandler := oauth.HandleDisconnect()

	// Start flow and extract state cookie + nonce from redirect URL.
	start := func() (stateVal, nonceVal string, stateCookie *http.Cookie) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start?return_to=/host", nil)
		startHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound {
			t.Fatalf("start status=%d", rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect: %v", err)
		}
		if loc.Query().Get("code_challenge_method") != "S256" || loc.Query().Get("code_challenge") == "" {
			t.Fatalf("missing PKCE S256 challenge")
		}
		for _, c := range rec.Result().Cookies() {
			if c.Name == oauthStateCookieName {
				stateCookie = c
			}
		}
		if stateCookie == nil {
			t.Fatalf("missing state cookie")
		}
		return loc.Query().Get("state"), loc.Query().Get("nonce"), stateCookie
	}

	// Nonce mismatch must revoke access token best-effort and redirect with nonce_mismatch.
	st, _, sc := start()
	mu.Lock()
	idTokenNonceOverride = "wrong-nonce-value"
	mu.Unlock()
	cbRec := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&code=code-1", nil)
	cbReq.AddCookie(sc)
	cbHandler.ServeHTTP(cbRec, cbReq)
	if loc := cbRec.Header().Get("Location"); loc != "/host?oauth_error=nonce_mismatch" {
		t.Fatalf("expected nonce_mismatch redirect, got %q", loc)
	}
	if revokeCount.Load() != 1 {
		t.Fatalf("expected 1 revoke call on nonce mismatch, got %d", revokeCount.Load())
	}

	// Cross-AAD replay: state cookie must not decrypt as session cookie.
	replayReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/", nil)
	replayReq.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sc.Value})
	if _, ok := oauth.ReadSession(replayReq); ok {
		t.Fatalf("expected state cookie rejected as session cookie via AAD binding")
	}

	// Duplicate state / code parameters rejected.
	dupRec := httptest.NewRecorder()
	dupReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&state=other&code=c1", nil)
	dupReq.AddCookie(sc)
	cbHandler.ServeHTTP(dupRec, dupReq)
	if loc := dupRec.Header().Get("Location"); loc != "/host?oauth_error=state_mismatch" {
		t.Fatalf("expected state_mismatch on duplicate state, got %q", loc)
	}
	dupCodeRec := httptest.NewRecorder()
	dupCodeReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&code=c1&code=c2", nil)
	dupCodeReq.AddCookie(sc)
	cbHandler.ServeHTTP(dupCodeRec, dupCodeReq)
	if loc := dupCodeRec.Header().Get("Location"); loc != "/host?oauth_error=invalid_code" {
		t.Fatalf("expected invalid_code on duplicate code, got %q", loc)
	}

	// Unsafe error query value is sanitized.
	errRec := httptest.NewRecorder()
	errReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st)+"&error=bad%20value!", nil)
	errReq.AddCookie(sc)
	cbHandler.ServeHTTP(errRec, errReq)
	if loc := errRec.Header().Get("Location"); loc != "/host?oauth_error=oauth_error" {
		t.Fatalf("expected sanitized oauth_error, got %q", loc)
	}

	// Happy path callback -> ReadSession boundary -> HandleDisconnect.
	st2, nonce2, sc2 := start()
	mu.Lock()
	idTokenNonceOverride = nonce2
	mu.Unlock()
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/callback?state="+url.QueryEscape(st2)+"&code=code-ok", nil)
	okReq.AddCookie(sc2)
	cbHandler.ServeHTTP(okRec, okReq)
	if loc := okRec.Header().Get("Location"); loc != "/host?oauth=connected" {
		t.Fatalf("expected connected redirect, got %q", loc)
	}
	var sessCookie *http.Cookie
	for _, c := range okRec.Result().Cookies() {
		if c.Name == GoogleOAuthCookieName {
			sessCookie = c
		}
	}
	if sessCookie == nil {
		t.Fatalf("expected session cookie set")
	}

	readReq := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/", nil)
	readReq.AddCookie(sessCookie)
	if sess, ok := oauth.ReadSession(readReq); !ok || sess.Email != "host@example.com" {
		t.Fatalf("ReadSession failed: ok=%v sess=%+v", ok, sess)
	}
	// Disconnect revokes and clears cookie.
	discRec := httptest.NewRecorder()
	discReq := httptest.NewRequest(http.MethodPost, "https://quiz.example.com/api/oauth/google/disconnect", nil)
	discReq.AddCookie(sessCookie)
	discHandler.ServeHTTP(discRec, discReq)
	if discRec.Code != http.StatusOK || revokeCount.Load() != 2 {
		t.Fatalf("expected disconnect 200 and revokeCount=2, got code=%d revokes=%d", discRec.Code, revokeCount.Load())
	}

	// sanitizeHostHeader edge cases.
	hostCases := map[string]string{
		"quiz.example.com":               "quiz.example.com",
		"quiz.example.com, proxy.local":  "quiz.example.com",
		"quiz.example.com:443":           "quiz.example.com:443",
		"quiz.example.com:":              "",
		"quiz.example.com:0":             "",
		"quiz.example.com:65536":         "",
		"quiz.example.com:0443":          "",
		"user@quiz.example.com":          "",
		"quiz.example.com/path":          "",
		"quiz.example.com\r\nEvil: true": "",
	}
	for in, want := range hostCases {
		if got := sanitizeHostHeader(in); got != want {
			t.Errorf("sanitizeHostHeader(%q) = %q, want %q", in, got, want)
		}
	}

	// Concurrent ReadSession + HandleStart under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/api/oauth/google/start", nil)
				startHandler.ServeHTTP(rec, req)
				if rec.Code != http.StatusFound {
					t.Errorf("concurrent start status=%d", rec.Code)
				}
				r2 := httptest.NewRequest(http.MethodGet, "https://quiz.example.com/", nil)
				r2.AddCookie(sessCookie)
				if _, ok := oauth.ReadSession(r2); !ok {
					t.Errorf("concurrent ReadSession failed")
				}
			}
		}()
	}
	wg.Wait()
}
