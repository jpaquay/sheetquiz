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
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type r274RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r274RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r274SignES256JWT(t *testing.T, priv *ecdsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, err := json.Marshal(map[string]any{"alg": "ES256", "kid": kid, "typ": "JWT"})
	if err != nil {
		t.Fatalf("marshal hdr: %v", err)
	}
	clBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(clBytes)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r274JWKSBody(kid string, pub *ecdsa.PublicKey) string {
	xBytes := make([]byte, 32)
	yBytes := make([]byte, 32)
	pub.X.FillBytes(xBytes)
	pub.Y.FillBytes(yBytes)
	b, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{
			{
				"kid": kid,
				"kty": "EC",
				"crv": "P-256",
				"use": "sig",
				"alg": "ES256",
				"x":   base64.RawURLEncoding.EncodeToString(xBytes),
				"y":   base64.RawURLEncoding.EncodeToString(yBytes),
			},
		},
	})
	return string(b)
}

func TestAuthHardenR274OAuthAuthURLHostnameAndFragmentGuards(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	for _, tc := range []struct {
		name    string
		authURL string
	}{
		{"empty hostname with port", "https://:8443/o/oauth2/v2/auth"},
		{"fragment forbidden by RFC 6749", "https://accounts.example.test/o/oauth2/v2/auth#frag"},
		{"userinfo forbidden", "https://user@accounts.example.test/o/oauth2/v2/auth"},
		{"non-http scheme", "ftp://accounts.example.test/o/oauth2/v2/auth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := NewGoogleOAuth(GoogleOAuthConfig{
				ClientID:     "client-r274",
				ClientSecret: "secret-r274",
				AuthURL:      tc.authURL,
				CookieKey:    key,
			})
			if err != nil {
				t.Fatalf("NewGoogleOAuth: %v", err)
			}
			req := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/oauth/google/start?return_to=/host", nil)
			rec := httptest.NewRecorder()
			g.HandleStart(nil)(rec, req)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("AuthURL=%q status=%d, want 500", tc.authURL, rec.Code)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatalf("AuthURL=%q must not set state cookie", tc.authURL)
			}
		})
	}

	t.Run("HandleStart sets PKCE S256 challenge and HandleCallback rejects dup params", func(t *testing.T) {
		g, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "client-r274",
			ClientSecret: "secret-r274",
			AuthURL:      "https://accounts.example.test/auth",
			TokenURL:     "https://oauth.example.test/token",
			UserInfoURL:  "https://oauth.example.test/userinfo",
			CookieKey:    key,
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		startReq := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/oauth/google/start?return_to=//evil.example", nil)
		startRec := httptest.NewRecorder()
		g.HandleStart(nil)(startRec, startReq)
		if startRec.Code != http.StatusFound {
			t.Fatalf("expected 302 redirect, got %d", startRec.Code)
		}
		loc, err := url.Parse(startRec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect: %v", err)
		}
		if loc.Query().Get("code_challenge_method") != "S256" || loc.Query().Get("code_challenge") == "" {
			t.Fatalf("missing PKCE S256 challenge in %s", loc.String())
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

		// Duplicate state query parameters must be rejected and clear the state cookie.
		cbReq := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/oauth/google/callback?state=a&state=b&code=c1", nil)
		cbReq.AddCookie(stateCookie)
		cbRec := httptest.NewRecorder()
		g.HandleCallback(nil)(cbRec, cbReq)
		if cbRec.Code != http.StatusFound || !strings.Contains(cbRec.Header().Get("Location"), "oauth_error=state_mismatch") {
			t.Fatalf("expected state_mismatch redirect, got status=%d loc=%q", cbRec.Code, cbRec.Header().Get("Location"))
		}
		cleared := false
		for _, c := range cbRec.Result().Cookies() {
			if c.Name == oauthStateCookieName && c.MaxAge < 0 {
				cleared = true
			}
		}
		if !cleared {
			t.Fatal("expected state cookie to be cleared on callback failure")
		}
	})
}

func TestAuthHardenR274IAPOversizedJWKRejectedAndKeyRotation(t *testing.T) {
	privOld, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key old: %v", err)
	}
	privNew, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key new: %v", err)
	}
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)

	t.Run("fetchAndStoreKeys rejects >1MiB JWK body without silent truncation", func(t *testing.T) {
		validPrefix := r274JWKSBody("kid-1", &privOld.PublicKey)
		// Valid JSON followed by trailing padding pushing total length strictly past 1 MiB.
		oversized := append([]byte(validPrefix), bytes.Repeat([]byte(" "), (1<<20)+64)...)

		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "aud-r274",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return now }
		v.httpClient = &http.Client{
			Transport: r274RoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(oversized)),
				}, nil
			}),
		}
		if err := v.fetchAndStoreKeys(context.Background()); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("expected oversized JWK error, got %v", err)
		}
	})

	t.Run("VerifyRequest rotates keys cleanly after cache TTL expiry", func(t *testing.T) {
		currentTime := now
		activeKid := "kid-old"
		activePub := &privOld.PublicKey
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "aud-r274",
			AdminEmails: ParseAdminEmails("host-user@example.test"),
			JWKURL:      "https://jwks.example.test/keys",
		})
		v.now = func() time.Time { return currentTime }
		v.refreshCooldown = 0
		v.httpClient = &http.Client{
			Transport: r274RoundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(r274JWKSBody(activeKid, activePub))),
				}, nil
			}),
		}

		tokOld := r274SignES256JWT(t, privOld, "kid-old", map[string]any{
			"iss":   iapIssuer,
			"aud":   "aud-r274",
			"sub":   "sub-1",
			"email": "host-user@example.test",
			"iat":   currentTime.Unix(),
			"exp":   currentTime.Add(5 * time.Minute).Unix(),
		})
		req := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
		req.Header.Set(IAPAssertionHeader, tokOld)
		ident, err := v.VerifyRequest(context.Background(), req)
		if err != nil || ident.Email != "host-user@example.test" || !ident.IsAdmin {
			t.Fatalf("old key verify failed: ident=%+v err=%v", ident, err)
		}

		// Rotate server key and advance past jwkCacheTTL.
		activeKid = "kid-new"
		activePub = &privNew.PublicKey
		currentTime = currentTime.Add(jwkCacheTTL + time.Second)
		tokNew := r274SignES256JWT(t, privNew, "kid-new", map[string]any{
			"iss":   iapIssuer,
			"aud":   "aud-r274",
			"sub":   "sub-1",
			"email": "host-user@example.test",
			"iat":   currentTime.Unix(),
			"exp":   currentTime.Add(5 * time.Minute).Unix(),
		})
		req2 := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
		req2.Header.Set(IAPAssertionHeader, tokNew)
		if _, err := v.VerifyRequest(context.Background(), req2); err != nil {
			t.Fatalf("new key verify failed after rotation: %v", err)
		}
		// Old key is no longer in refreshed key set.
		if _, err := v.VerifyRequest(context.Background(), req); err == nil {
			t.Fatal("expected old expired/rotated token to be rejected")
		}
	})
}

func TestAuthHardenR274SessionSignerCrossRoomAndSubkeyIsolation(t *testing.T) {
	master := "master-secret-r274-0123456789abcdef"
	signer, err := NewSigner(master)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	base := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	signer.now = func() time.Time { return base }

	// Host token for room ALPHA must not validate for room BETA or as player role.
	hTok := signer.SignHostWithTTL("alpha", 5*time.Minute)
	if role, _, ok := signer.Verify(hTok, "ALPHA"); !ok || role != RoleHost {
		t.Fatalf("expected lowercase room code normalized on sign, got role=%q ok=%v", role, ok)
	}
	if _, _, ok := signer.Verify(hTok, "BETA"); ok {
		t.Fatal("host token must not verify for another room")
	}

	// Negative/zero TTL falls back to DefaultSessionTTL.
	defaultTok := signer.SignPlayerWithTTL("ALPHA", "p-unit", 0)
	if role, pid, ok := signer.Verify(defaultTok, "ALPHA"); !ok || role != RolePlayer || pid != "p-unit" {
		t.Fatalf("expected default TTL fallback token to verify, got role=%q pid=%q ok=%v", role, pid, ok)
	}
	signer.now = func() time.Time { return base.Add(DefaultSessionTTL + time.Second) }
	if _, _, ok := signer.Verify(defaultTok, "ALPHA"); ok {
		t.Fatal("expected default TTL token to expire after DefaultSessionTTL")
	}

	// Invalid room/player chars are rejected cleanly.
	if tok := signer.SignHost("BAD|ROOM"); tok != "" {
		t.Fatalf("expected empty token for pipe delimiter in room code, got %q", tok)
	}
	if tok := signer.SignPlayer("ALPHA", "bad\nplayer"); tok != "" {
		t.Fatalf("expected empty token for newline in player id, got %q", tok)
	}

	// DeriveSubkey yields distinct outputs per domain label.
	k1 := DeriveSubkey([]byte(master), subkeyLabelSessionHMAC)
	k2 := DeriveSubkey([]byte(master), subkeyLabelProxyHMAC)
	k3 := DeriveSubkey([]byte(master), subkeyLabelOAuthAESGCM)
	if bytes.Equal(k1, k2) || bytes.Equal(k1, k3) || bytes.Equal(k2, k3) {
		t.Fatal("expected distinct derived subkeys across domains")
	}
}

func TestAuthHardenR274ConcurrentOAuthIAPAndSignerRace(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	jwksJSON := r274JWKSBody("kid-race", &priv.PublicKey)

	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-race-r274",
		AdminEmails:       ParseAdminEmails("host-user@example.test"),
		JWKURL:            "https://jwks.example.test/keys",
		ProxySharedSecret: bytes.Repeat([]byte{0x19}, 32),
	})
	v.now = func() time.Time { return now }
	v.httpClient = &http.Client{
		Transport: r274RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(jwksJSON)),
			}, nil
		}),
	}
	tok := r274SignES256JWT(t, priv, "kid-race", map[string]any{
		"iss":   iapIssuer,
		"aud":   "aud-race-r274",
		"sub":   "sub-race",
		"email": "host-user@example.test",
		"iat":   now.Unix(),
		"exp":   now.Add(10 * time.Minute).Unix(),
	})

	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r274",
		ClientSecret: "secret-r274",
		AuthURL:      "https://accounts.example.test/auth",
		CookieKey:    bytes.Repeat([]byte{0x7a}, 32),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	signer, err := NewSigner("race-signer-r274")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				req := httptest.NewRequest(http.MethodGet, "https://app.example.test/host", nil)
				req.Header.Set(IAPAssertionHeader, tok)
				if _, err := v.VerifyRequest(context.Background(), req); err != nil {
					t.Errorf("worker %d: VerifyRequest: %v", id, err)
				}
				rec := httptest.NewRecorder()
				startReq := httptest.NewRequest(http.MethodGet, "https://app.example.test/api/oauth/google/start", nil)
				g.HandleStart(nil)(rec, startReq)
				if rec.Code != http.StatusFound {
					t.Errorf("worker %d: HandleStart status=%d", id, rec.Code)
				}
				pt := signer.SignPlayer("R274", "p-race")
				if role, pid, ok := signer.Verify(pt, "R274"); !ok || role != RolePlayer || pid != "p-race" {
					t.Errorf("worker %d: player token failed verify: role=%q pid=%q ok=%v", id, role, pid, ok)
				}
			}
		}(i)
	}
	wg.Wait()
}
