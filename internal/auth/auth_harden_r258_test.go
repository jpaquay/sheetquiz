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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func padR258Bytes32(b []byte) []byte {
	if len(b) >= 32 {
		return b[len(b)-32:]
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func signR258JWT(t *testing.T, priv *ecdsa.PrivateKey, header, claims map[string]any) string {
	t.Helper()
	hRaw, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	cRaw, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	unsigned := base64.RawURLEncoding.EncodeToString(hRaw) + "." + base64.RawURLEncoding.EncodeToString(cRaw)
	sum := sha256.Sum256([]byte(unsigned))
	rInt, sInt, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := append(padR258Bytes32(rInt.Bytes()), padR258Bytes32(sInt.Bytes())...)
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestAuthHardenR258ExchangeCodeStrictJSONAndSizeLimit(t *testing.T) {
	badBodies := map[string]string{
		"duplicate_access_token": `{"access_token":"tok-1","access_token":"tok-2","token_type":"Bearer"}`,
		"non_canonical_access":   `{"ACCESS_TOKEN":"tok-1","token_type":"Bearer"}`,
		"non_canonical_type":     `{"access_token":"tok-1","Token_Type":"Bearer"}`,
		"non_canonical_expires":  `{"access_token":"tok-1","EXPIRES_IN":3600}`,
		"non_canonical_id_token": `{"access_token":"tok-1","ID_TOKEN":"a.b.c"}`,
		"trailing_garbage":       `{"access_token":"tok-1","token_type":"Bearer"} {"extra":true}`,
		"invalid_utf8":           "{\"access_token\":\"tok-\xff\"}",
		"oversized_body":         `{"access_token":"tok-1","pad":"` + strings.Repeat("x", 1<<20) + `"}`,
	}
	for name, body := range badBodies {
		t.Run("reject_"+name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			g, err := NewGoogleOAuth(GoogleOAuthConfig{
				ClientID:     "client-r258",
				ClientSecret: "secret-r258",
				TokenURL:     srv.URL,
			})
			if err != nil {
				t.Fatalf("NewGoogleOAuth: %v", err)
			}
			if _, err := g.exchangeCode(context.Background(), "code-1", "https://app.example.test/cb", "verifier-1"); err == nil {
				t.Fatalf("%s: expected exchangeCode error, got nil", name)
			}
		})
	}

	t.Run("accept_extra_fields_and_mixed_case_bearer", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"tok-ok","expires_in":120,"token_type":"bEaReR","scope":"openid email"}`))
		}))
		defer srv.Close()

		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-r258",
			ClientSecret: "secret-r258",
			TokenURL:     srv.URL,
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		tok, err := g.exchangeCode(context.Background(), "code-ok", "https://app.example.test/cb", "verifier-ok")
		if err != nil {
			t.Fatalf("expected valid token response, got %v", err)
		}
		if tok.AccessToken != "tok-ok" || tok.ExpiresIn != 120 {
			t.Fatalf("unexpected token response: %+v", tok)
		}
	})
}

func TestAuthHardenR258IAPClockRollbackAndSingleProxyHeader(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	var fetches atomic.Int64
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k-r258",
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(padR258Bytes32(priv.PublicKey.X.Bytes())),
				"y":   base64.RawURLEncoding.EncodeToString(padR258Bytes32(priv.PublicKey.Y.Bytes())),
			}},
		})
	}))
	defer jwkSrv.Close()

	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var clk atomic.Int64
	clk.Store(base.UnixNano())
	proxySecret := []byte("r258-iap-proxy-secret-32-bytes!!")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "/projects/123/global/backendServices/456",
		AdminEmails:       map[string]struct{}{"admin@example.test": {}},
		JWKURL:            jwkSrv.URL,
		ProxySharedSecret: proxySecret,
	})
	v.now = func() time.Time { return time.Unix(0, clk.Load()).UTC() }

	tok := signR258JWT(t, priv,
		map[string]any{"alg": "ES256", "kid": "k-r258"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/123/global/backendServices/456",
			"sub":   "accounts.google.com:1",
			"email": "admin@example.test",
			"iat":   base.Add(-2 * time.Minute).Unix(),
			"exp":   base.Add(10 * time.Minute).Unix(),
		},
	)

	// Initial fetch populates cache at base.
	if _, err := v.VerifyToken(context.Background(), tok, base); err != nil {
		t.Fatalf("initial VerifyToken failed: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("initial fetches = %d, want 1", got)
	}

	// Backward clock jitter keeps the cached key warm without triggering a refetch storm.
	clk.Store(base.Add(-90 * time.Second).UnixNano())
	if _, err := v.VerifyToken(context.Background(), tok, base.Add(-90*time.Second)); err != nil {
		t.Fatalf("rollback VerifyToken failed: %v", err)
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("expected rollback to reuse warm cache, fetches = %d, want 1", got)
	}

	// VerifyRequest with whitespace-only IAPAssertionHeader falls through to proxy headers.
	clk.Store(base.UnixNano())
	reqFallback := httptest.NewRequest(http.MethodGet, "/", nil)
	reqFallback.Header.Add(IAPAssertionHeader, "   ")
	reqFallback.Header.Add(IAPAssertionHeader, "\t")
	reqFallback.Header.Set(ProxyIAPAssertionHeader, tok)
	reqFallback.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, tok, base))
	if ident, err := v.VerifyRequest(context.Background(), reqFallback); err != nil || !ident.IsAdmin {
		t.Fatalf("whitespace IAP header fallback = (%+v, %v), want admin", ident, err)
	}

	// Only one proxy header present returns ErrIAPMissingHeader.
	reqOnlyJWT := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOnlyJWT.Header.Set(ProxyIAPAssertionHeader, tok)
	if _, err := v.VerifyRequest(context.Background(), reqOnlyJWT); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("only ProxyIAPAssertionHeader err = %v, want ErrIAPMissingHeader", err)
	}
	reqOnlyAuth := httptest.NewRequest(http.MethodGet, "/", nil)
	reqOnlyAuth.Header.Set(ProxyAuthHeader, SignProxyAssertion(proxySecret, tok, base))
	if _, err := v.VerifyRequest(context.Background(), reqOnlyAuth); !errors.Is(err, ErrIAPMissingHeader) {
		t.Fatalf("only ProxyAuthHeader err = %v, want ErrIAPMissingHeader", err)
	}

	// Comma/whitespace-only audience must fail closed.
	emptyAudV := NewIAPVerifier(IAPConfig{Audience: " , , "})
	if emptyAudV.matchesAudience("") || emptyAudV.matchesAudience("anything") {
		t.Fatal("comma-only audience must fail closed")
	}
}

func TestAuthHardenR258SessionExactExpiryAndStrictJSONEscapes(t *testing.T) {
	signer, err := NewSigner("r258-session-secret-32-bytes-ok!")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	signer.now = func() time.Time { return base }

	tok := signer.SignHostWithTTL("ab12", 10*time.Second)
	if tok == "" {
		t.Fatal("expected valid host token")
	}
	if _, _, ok := signer.VerifyAt(tok, "AB12", base.Add(9*time.Second)); !ok {
		t.Fatal("expected valid at exp-1s")
	}
	if _, _, ok := signer.VerifyAt(tok, "AB12", base.Add(10*time.Second)); ok {
		t.Fatal("expected rejected at exact exp == unixNow")
	}

	// Non-positive TTL defaults to DefaultSessionTTL.
	if defaultTok := signer.SignHostWithTTL("R258", 0); defaultTok == "" {
		t.Fatal("expected ttl=0 to default")
	}
	if negTok := signer.SignPlayerWithTTL("R258", "p1", -5*time.Second); negTok == "" {
		t.Fatal("expected ttl<0 to default")
	}

	// When now+ttl yields exp <= 0, SignHostWithTTL fails closed with empty string.
	signer.now = func() time.Time { return time.Unix(-100, 0).UTC() }
	if wrapped := signer.SignHostWithTTL("R258", 50*time.Second); wrapped != "" {
		t.Fatalf("expected exp <= 0 token to be rejected, got %q", wrapped)
	}
	signer.now = func() time.Time { return base }

	for _, badPlayer := range []string{"", "a|b", "a\x7fb", "a\u00a0b", "a\u200bb", "bad\xff"} {
		if got := signer.SignPlayerWithTTL("R258", badPlayer, time.Minute); got != "" {
			t.Errorf("SignPlayerWithTTL(%q) = %q, want empty", badPlayer, got)
		}
	}

	// decodeStrictJSONObject rejects Unicode-escaped duplicate keys and non-canonical escaped keys.
	var dst map[string]any
	if err := decodeStrictJSONObject([]byte(`{"a":1,"\u0061":2}`), []string{"a"}, &dst); err == nil {
		t.Fatal("expected unicode-escaped duplicate key to be rejected")
	}
	if err := decodeStrictJSONObject([]byte(`{"\u0045mail":"x@example.test"}`), []string{"email"}, &dst); err == nil {
		t.Fatal("expected non-canonical unicode-escaped key casing to be rejected")
	}
	if err := decodeStrictJSONObject([]byte(`{"email":"x@example.test","nested":{"k":1,"k":2}}`), []string{"email"}, &dst); err != nil {
		t.Fatalf("nested duplicate key should not fail top-level strict check: %v", err)
	}

	// SetHostCookie / SetPlayerCookie handle nil writer and request safely.
	SetHostCookie(nil, nil, "tok")
	SetPlayerCookie(nil, nil, "tok")

	// IsTrustedProxyAddr and IsHTTPS edge cases.
	if !IsTrustedProxyAddr("[::ffff:127.0.0.1]:8080") {
		t.Error("expected v4-mapped loopback trusted")
	}
	if !IsTrustedProxyAddr("[::ffff:100.64.0.5]:443") {
		t.Error("expected v4-mapped CGNAT trusted")
	}
	if IsTrustedProxyAddr("[fe80::1%eth0]:8080") {
		t.Error("expected IPv6 zone ID untrusted")
	}
	rUntrusted := httptest.NewRequest(http.MethodGet, "http://example.test", nil)
	rUntrusted.RemoteAddr = "203.0.113.5:443"
	rUntrusted.Header.Set("X-Forwarded-Proto", "https, http")
	if IsHTTPS(rUntrusted) {
		t.Error("expected untrusted public proxy X-Forwarded-Proto ignored")
	}
	rTrusted := httptest.NewRequest(http.MethodGet, "http://example.test", nil)
	rTrusted.RemoteAddr = "100.64.0.1:443"
	rTrusted.Header.Set("X-Forwarded-Proto", "https, http")
	if !IsHTTPS(rTrusted) {
		t.Error("expected trusted CGNAT proxy X-Forwarded-Proto honored")
	}

	var nilSigner *Signer
	if nilSigner.KeyMaterial() != nil {
		t.Fatal("nil signer KeyMaterial must be nil")
	}
	emptyKeySigner := &Signer{}
	if emptyKeySigner.KeyMaterial() != nil {
		t.Fatal("empty signer KeyMaterial must be nil")
	}
}

func TestAuthHardenR258ConcurrentClockRollbackRefreshAndOAuthRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	jwkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]string{{
				"kid": "k-r258-race",
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(padR258Bytes32(priv.PublicKey.X.Bytes())),
				"y":   base64.RawURLEncoding.EncodeToString(padR258Bytes32(priv.PublicKey.Y.Bytes())),
			}},
		})
	}))
	defer jwkSrv.Close()

	tokSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok-race","expires_in":300,"token_type":"Bearer"}`))
	}))
	defer tokSrv.Close()

	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	var clk atomic.Int64
	clk.Store(base.UnixNano())
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    "/projects/9/global/backendServices/9",
		AdminEmails: map[string]struct{}{"ops@example.test": {}},
		JWKURL:      jwkSrv.URL,
	})
	v.now = func() time.Time { return time.Unix(0, clk.Load()).UTC() }
	tok := signR258JWT(t, priv,
		map[string]any{"alg": "ES256", "kid": "k-r258-race"},
		map[string]any{
			"iss":   iapIssuer,
			"aud":   "/projects/9/global/backendServices/9",
			"sub":   "accounts.google.com:9",
			"email": "ops@example.test",
			"iat":   base.Add(-5 * time.Minute).Unix(),
			"exp":   base.Add(30 * time.Minute).Unix(),
		},
	)
	g, err := NewGoogleOAuth(GoogleOAuthConfig{ClientID: "c", ClientSecret: "s", TokenURL: tokSrv.URL})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	signer, err := NewSigner("r258-concurrent-signer-secret-32")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 15; j++ {
				offset := time.Duration(((i+j)%5)-2) * 30 * time.Second
				clk.Store(base.Add(offset).UnixNano())
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.Header.Set(IAPAssertionHeader, tok)
				_, _ = v.VerifyRequest(context.Background(), req)
				_, _ = g.exchangeCode(context.Background(), "code", "https://app.example.test/cb", "ver")
				pt := signer.SignPlayer("R258", "p-race")
				_, _, _ = signer.VerifyAt(pt, "R258", base.Add(time.Minute))
			}
		}()
	}
	wg.Wait()
}
