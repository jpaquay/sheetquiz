package auth

import (
	"context"
	"crypto/ecdsa"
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

type r43RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r43RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func r43NewIAPVerifier(priv *ecdsa.PrivateKey, kid, audience string, admins []string, now time.Time) *IAPVerifier {
	adminSet := make(map[string]struct{}, len(admins))
	for _, a := range admins {
		adminSet[strings.ToLower(strings.TrimSpace(a))] = struct{}{}
	}
	v := NewIAPVerifier(IAPConfig{
		Required:    true,
		Audience:    audience,
		AdminEmails: adminSet,
		JWKURL:      "https://jwks.example.test/keys",
	})
	v.now = func() time.Time { return now }
	v.mu.Lock()
	v.keys[kid] = &priv.PublicKey
	v.fetchedAt = now
	v.mu.Unlock()
	return v
}

func r43NewOAuth(t *testing.T, rt http.RoundTripper, now time.Time) *GoogleOAuth {
	t.Helper()
	g, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "client-r43.example.test",
		ClientSecret: "secret-r43-placeholder",
		RedirectURL:  "https://quiz.example.test/oauth/callback",
		AuthURL:      "https://auth.example.test/authorize",
		TokenURL:     "https://token.example.test/token",
		UserInfoURL:  "https://userinfo.example.test/me",
		RevokeURL:    "https://revoke.example.test/revoke",
		CookieKey:    []byte("r43-cookie-master-key-for-tests!"),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	g.now = func() time.Time { return now }
	if rt != nil {
		g.httpClient = &http.Client{Transport: rt}
	}
	return g
}

func r43SignRawPayloadES256(t *testing.T, priv *ecdsa.PrivateKey, kid, rawPayloadB64 string) string {
	t.Helper()
	hb, err := json.Marshal(map[string]any{"alg": "ES256", "kid": kid})
	if err != nil {
		t.Fatalf("marshal header: %v", err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + rawPayloadB64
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

func TestAuthEdgesR43OAuthIAPUnauthorizedAndInvalidPaths(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	priv := r2MustES256Key(t)
	const kid = "kid-r43"
	const aud = "/projects/12345/apps/example-r43"
	verifier := r43NewIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, now)
	oauth := r43NewOAuth(t, nil, now)

	unauthorizedJWT := r2SignES256JWT(t, priv, map[string]any{
		"alg": "ES256",
		"kid": kid,
	}, map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   "accounts.google.com:outsider-r43",
		"email": "outsider@example.test",
		"iat":   now.Add(-time.Minute).Unix(),
		"exp":   now.Add(10 * time.Minute).Unix(),
	})

	t.Run("handle_start_iap_unauthorized_returns_403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/start", nil)
		req.Header.Set(IAPAssertionHeader, unauthorizedJWT)
		rec := httptest.NewRecorder()
		oauth.HandleStart(verifier)(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})

	sealState := func(t *testing.T, stateVal string) string {
		t.Helper()
		sealed, err := oauth.sealJSONWithAAD(oauthStatePayload{
			State:         stateVal,
			Nonce:         "nonce-r43",
			CodeVerifier:  "verifier-r43",
			ExpectedEmail: "admin@example.test",
			ReturnTo:      "/host",
			ExpiresAt:     now.Add(5 * time.Minute).Unix(),
		}, oauthAADState)
		if err != nil {
			t.Fatalf("sealJSONWithAAD: %v", err)
		}
		return sealed
	}

	t.Run("handle_callback_iap_missing_returns_401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/callback?state=st-r43&code=code-r43", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealState(t, "st-r43")})
		rec := httptest.NewRecorder()
		oauth.HandleCallback(verifier)(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusUnauthorized)
		}
	})

	t.Run("handle_callback_iap_unauthorized_returns_403", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/callback?state=st-r43&code=code-r43", nil)
		req.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealState(t, "st-r43")})
		req.Header.Set(IAPAssertionHeader, unauthorizedJWT)
		rec := httptest.NewRecorder()
		oauth.HandleCallback(verifier)(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("got status %d, want %d", rec.Code, http.StatusForbidden)
		}
	})
}

func TestAuthEdgesR43RevokeExchangeFetchAndIAPErrorPaths(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	transportErr := errors.New("offline transport boom")

	t.Run("revoke_best_effort_nil_context_uses_background", func(t *testing.T) {
		var calls atomic.Int32
		oauth := r43NewOAuth(t, r43RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			return rec.Result(), nil
		}), now)

		// Pass nil context intentionally to exercise fallback to context.Background().
		var nilCtx context.Context
		oauth.revokeTokenBestEffort(nilCtx, "tok-r43-valid")
		if calls.Load() != 1 {
			t.Fatalf("expected 1 revoke call, got %d", calls.Load())
		}
	})

	t.Run("oauth_request_build_and_transport_errors", func(t *testing.T) {
		badURLOAuth := r43NewOAuth(t, r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		}), now)
		badURLOAuth.cfg.RevokeURL = "https://revoke.example.test/bad"
		badURLOAuth.cfg.TokenURL = "https://token.example.test/bad"
		badURLOAuth.cfg.UserInfoURL = "https://userinfo.example.test/bad"

		if err := badURLOAuth.revokeToken(context.Background(), "tok"); err == nil {
			t.Error("expected revokeToken URL error")
		}
		if _, err := badURLOAuth.exchangeCode(context.Background(), "code", "https://quiz.example.test/cb", "ver"); err == nil {
			t.Error("expected exchangeCode URL error")
		}
		if _, err := badURLOAuth.fetchUserEmail(context.Background(), "tok"); err == nil {
			t.Error("expected fetchUserEmail URL error")
		}

		netErrOAuth := r43NewOAuth(t, r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		}), now)
		if err := netErrOAuth.revokeToken(context.Background(), "tok"); !errors.Is(err, transportErr) {
			t.Errorf("revokeToken got %v, want %v", err, transportErr)
		}
		if _, err := netErrOAuth.exchangeCode(context.Background(), "code", "https://quiz.example.test/cb", "ver"); !errors.Is(err, transportErr) {
			t.Errorf("exchangeCode got %v, want %v", err, transportErr)
		}
		if _, err := netErrOAuth.fetchUserEmail(context.Background(), "tok"); !errors.Is(err, transportErr) {
			t.Errorf("fetchUserEmail got %v, want %v", err, transportErr)
		}
	})

	t.Run("iap_single_header_nil_and_invalid_payload_and_jwk_errors", func(t *testing.T) {
		if val, ok := singleHeaderValue(nil, IAPAssertionHeader); val != "" || !ok {
			t.Fatalf("singleHeaderValue(nil) = (%q, %v), want (empty, true)", val, ok)
		}

		priv := r2MustES256Key(t)
		const kid = "kid-r43-b64"
		const aud = "/projects/12345/apps/example-r43"
		verifier := r43NewIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, now)

		// Sign an invalid base64url payload ("***") with a valid ES256 key to hit payload decode error.
		badPayloadTok := r43SignRawPayloadES256(t, priv, kid, "***")
		if _, err := verifier.VerifyToken(context.Background(), badPayloadTok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("VerifyToken bad payload got %v, want %v", err, ErrIAPInvalidToken)
		}

		badURLVerifier := NewIAPVerifier(IAPConfig{
			Required: true,
			Audience: aud,
			JWKURL:   "https://jwks.example.test/bad",
		})
		if err := badURLVerifier.fetchAndStoreKeys(context.Background()); err == nil {
			t.Error("expected fetchAndStoreKeys URL error")
		}

		errVerifier := NewIAPVerifier(IAPConfig{
			Required: true,
			Audience: aud,
			JWKURL:   "https://jwks.example.test/keys",
		})
		errVerifier.httpClient = &http.Client{Transport: r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		})}
		if err := errVerifier.fetchAndStoreKeys(context.Background()); !errors.Is(err, transportErr) {
			t.Errorf("fetchAndStoreKeys got %v, want %v", err, transportErr)
		}
	})
}

func TestAuthEdgesR43ConcurrentIAPAndRevokeRace(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	priv := r2MustES256Key(t)
	const kid = "kid-r43-race"
	const aud = "/projects/12345/apps/example-r43"
	verifier := r43NewIAPVerifier(priv, kid, aud, []string{"admin@example.test"}, now)

	var revokeCalls atomic.Int32
	oauth := r43NewOAuth(t, r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
		revokeCalls.Add(1)
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusOK)
		return rec.Result(), nil
	}), now)

	unauthorizedJWT := r2SignES256JWT(t, priv, map[string]any{
		"alg": "ES256",
		"kid": kid,
	}, map[string]any{
		"iss":   iapIssuer,
		"aud":   aud,
		"sub":   "accounts.google.com:outsider-race",
		"email": "outsider@example.test",
		"iat":   now.Add(-time.Minute).Unix(),
		"exp":   now.Add(10 * time.Minute).Unix(),
	})

	sealedState, err := oauth.sealJSONWithAAD(oauthStatePayload{
		State:         "st-race",
		Nonce:         "nonce-race",
		CodeVerifier:  "ver-race",
		ExpectedEmail: "admin@example.test",
		ReturnTo:      "/host",
		ExpiresAt:     now.Add(5 * time.Minute).Unix(),
	}, oauthAADState)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if val, ok := singleHeaderValue(nil, IAPAssertionHeader); val != "" || !ok {
				t.Errorf("singleHeaderValue(nil) = (%q, %v)", val, ok)
			}
			reqStart := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/start", nil)
			reqStart.Header.Set(IAPAssertionHeader, unauthorizedJWT)
			recStart := httptest.NewRecorder()
			oauth.HandleStart(verifier)(recStart, reqStart)
			if recStart.Code != http.StatusForbidden {
				t.Errorf("HandleStart status = %d, want 403", recStart.Code)
			}

			reqCB := httptest.NewRequest(http.MethodGet, "https://quiz.example.test/oauth/callback?state=st-race&code=code-race", nil)
			reqCB.AddCookie(&http.Cookie{Name: oauthStateCookieName, Value: sealedState})
			if idx%2 == 0 {
				reqCB.Header.Set(IAPAssertionHeader, unauthorizedJWT)
			}
			recCB := httptest.NewRecorder()
			oauth.HandleCallback(verifier)(recCB, reqCB)
			want := http.StatusUnauthorized
			if idx%2 == 0 {
				want = http.StatusForbidden
			}
			if recCB.Code != want {
				t.Errorf("HandleCallback status = %d, want %d", recCB.Code, want)
			}

			var nilCtx context.Context
			oauth.revokeTokenBestEffort(nilCtx, "tok-r43-race")
		}(i)
	}
	wg.Wait()

	if revokeCalls.Load() != 32 {
		t.Fatalf("expected 32 revoke calls, got %d", revokeCalls.Load())
	}
}
