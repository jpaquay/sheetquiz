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
	"testing"
	"time"
)

func r70SignRawJWT(t *testing.T, key *ecdsa.PrivateKey, headerRaw, payloadRaw string) string {
	t.Helper()
	hdrB64 := base64.RawURLEncoding.EncodeToString([]byte(headerRaw))
	plB64 := base64.RawURLEncoding.EncodeToString([]byte(payloadRaw))
	sigInput := hdrB64 + "." + plB64
	digest := sha256.Sum256([]byte(sigInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return sigInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func r70MutateLastBase64Bits(t *testing.T, seg string) string {
	t.Helper()
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if len(seg) == 0 {
		t.Fatal("empty base64url segment")
	}
	idx := strings.IndexByte(alphabet, seg[len(seg)-1])
	if idx < 0 {
		t.Fatalf("invalid base64url char %q", seg[len(seg)-1])
	}
	// Flip lowest unused bit (valid only when len(seg)%4 is 2 or 3).
	return seg[:len(seg)-1] + string(alphabet[idx^1])
}

func TestAuthHardenR70UnicodeCaseFoldingAndControlChars(t *testing.T) {
	t.Run("ascii_case_helpers", func(t *testing.T) {
		upperCases := []struct {
			in   string
			want string
		}{
			{"ab12", "AB12"},
			{"AB12", "AB12"},
			{"\u0131d", "\u0131D"},     // Turkish dotless i must NOT fold to 'I'
			{"\u017foom", "\u017fOOM"}, // Latin long s must NOT fold to 'S'
			{"\u00dfx", "\u00dfX"},     // German sharp s must NOT expand to "SS"
		}
		for _, tc := range upperCases {
			if got := asciiToUpper(tc.in); got != tc.want {
				t.Errorf("asciiToUpper(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}

		lowerCases := []struct {
			in   string
			want string
		}{
			{"Admin@Example.TEST", "admin@example.test"},
			{"\u212a@example.test", "\u212a@example.test"}, // Kelvin sign must NOT fold to 'k'
		}
		for _, tc := range lowerCases {
			if got := asciiToLower(tc.in); got != tc.want {
				t.Errorf("asciiToLower(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("session_room_and_token_unicode_boundaries", func(t *testing.T) {
		s, err := NewSigner("dummy-secret-r70")
		if err != nil {
			t.Fatalf("NewSigner: %v", err)
		}
		base := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		s.now = func() time.Time { return base }

		hostTok := s.SignHostWithTTL("ROOM1", time.Minute)
		if hostTok == "" {
			t.Fatal("SignHostWithTTL failed for valid ASCII room")
		}
		if _, _, ok := s.VerifyAt(hostTok, "room1", base.Add(time.Second)); !ok {
			t.Fatal("VerifyAt must match ASCII case-folded room")
		}
		// Confusable non-ASCII rooms must NOT alias ASCII rooms.
		tokID := s.SignHostWithTTL("ID", time.Minute)
		if _, _, ok := s.VerifyAt(tokID, "\u0131d", base.Add(time.Second)); ok {
			t.Fatal("VerifyAt accepted U+0131 dotless i as ASCII I")
		}
		tokSO := s.SignHostWithTTL("SO", time.Minute)
		if _, _, ok := s.VerifyAt(tokSO, "\u017fo", base.Add(time.Second)); ok {
			t.Fatal("VerifyAt accepted U+017F long s as ASCII S")
		}
		tokSS := s.SignHostWithTTL("SS", time.Minute)
		if _, _, ok := s.VerifyAt(tokSS, "\u00df", base.Add(time.Second)); ok {
			t.Fatal("VerifyAt accepted U+00DF sharp s as ASCII SS")
		}

		// Invalid UTF-8, C1 control, NBSP, and bidi format characters must be rejected.
		badVals := []string{
			"p\xffid",
			"p\xc0\xafid",
			"p\u0085id",
			"p\u00a0id",
			"p\u200bid",
			"p\u202eid",
			"p\ufeffid",
		}
		for _, bad := range badVals {
			if !hasInvalidTokenChars(bad) {
				t.Errorf("hasInvalidTokenChars(%q) = false, want true", bad)
			}
			if got := s.SignPlayerWithTTL("ROOM1", bad, time.Minute); got != "" {
				t.Errorf("SignPlayerWithTTL accepted invalid playerID %q", bad)
			}
			if got := s.SignHostWithTTL(bad, time.Minute); got != "" {
				t.Errorf("SignHostWithTTL accepted invalid roomCode %q", bad)
			}
		}
	})

	t.Run("oauth_and_iap_email_unicode_boundaries", func(t *testing.T) {
		if constantTimeEqualFold("\u212a@example.test", "k@example.test") {
			t.Fatal("constantTimeEqualFold matched Kelvin sign U+212A with ASCII k")
		}
		if !constantTimeEqualFold("K@Example.TEST", "k@example.test") {
			t.Fatal("constantTimeEqualFold failed on ASCII case difference")
		}

		admins := ParseAdminEmails("k@example.test,bad\u00a0@example.test,bad\u202e@example.test,bad\xff@example.test,bad\u0085@example.test")
		if len(admins) != 1 {
			t.Fatalf("ParseAdminEmails count = %d, want 1", len(admins))
		}
		v := NewIAPVerifier(IAPConfig{Required: true, Audience: "aud-r70", AdminEmails: admins})
		if v.IsAllowedEmail("\u212a@example.test") {
			t.Fatal("IsAllowedEmail matched Kelvin sign U+212A against ASCII k allowlist")
		}
		if !v.IsAllowedEmail("K@EXAMPLE.TEST") {
			t.Fatal("IsAllowedEmail rejected valid ASCII uppercase email")
		}

		// Invalid UTF-8, Unicode whitespace, C1 controls, and format chars rejected by token/header helpers.
		for _, bad := range []string{"tok\xff", "tok\u0085", "tok\u00a0", "tok\u200b", "tok\u202e", "tok\ufeff"} {
			if !hasUnsafeOAuthTokenChar(bad) {
				t.Errorf("hasUnsafeOAuthTokenChar(%q) = false, want true", bad)
			}
			if !hasUnsafeHeaderRune(bad) && !strings.ContainsFunc(bad, func(r rune) bool { return r == '\u00a0' }) {
				t.Errorf("hasUnsafeHeaderRune(%q) = false, want true", bad)
			}
		}

		// sanitizeHostHeader rejects Unicode controls/bidi/NBSP and leading-zero ports.
		for _, h := range []string{
			"host.example.test:080",
			"host.example.test:0443",
			"host\u00a0.example.test",
			"host\u202e.example.test",
			"host\u0085.example.test",
		} {
			if got := sanitizeHostHeader(h); got != "" {
				t.Errorf("sanitizeHostHeader(%q) = %q, want empty", h, got)
			}
		}
	})
}

func TestAuthHardenR70StrictBase64AndJSONObjectValidation(t *testing.T) {
	t.Run("decode_strict_json_object", func(t *testing.T) {
		cases := []struct {
			name    string
			data    string
			canon   []string
			wantErr bool
		}{
			{"valid", `{"alg":"ES256","kid":"k1","extra":{"nested":1}}`, []string{"alg", "kid"}, false},
			{"dup_key", `{"alg":"ES256","alg":"none"}`, []string{"alg"}, true},
			{"non_canonical_case", `{"ALG":"ES256","kid":"k1"}`, []string{"alg", "kid"}, true},
			{"unicode_fold_case", `{"` + "\u212a" + `id":"k1"}`, []string{"kid"}, true},
			{"trailing_data", `{"alg":"ES256"} {}`, []string{"alg"}, true},
			{"array_root", `["alg"]`, []string{"alg"}, true},
			{"invalid_utf8", "{\"alg\":\"ES256\",\"x\":\"\xff\"}", []string{"alg"}, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var dst map[string]any
				err := decodeStrictJSONObject([]byte(tc.data), tc.canon, &dst)
				if (err != nil) != tc.wantErr {
					t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
				}
			})
		}
	})

	t.Run("iap_rejects_malleable_base64_dup_claims_and_ambiguous_jwk", func(t *testing.T) {
		key1, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("GenerateKey 1: %v", err)
		}
		key2, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("GenerateKey 2: %v", err)
		}
		x1 := base64.RawURLEncoding.EncodeToString(key1.X.Bytes())
		y1 := base64.RawURLEncoding.EncodeToString(key1.Y.Bytes())
		x2 := base64.RawURLEncoding.EncodeToString(key2.X.Bytes())
		y2 := base64.RawURLEncoding.EncodeToString(key2.Y.Bytes())

		// Ambiguous duplicate kid with different keys must be excluded from parsed JWK set.
		jwksJSON, _ := json.Marshal(map[string]any{
			"keys": []map[string]string{
				{"kid": "k-good", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x1, "y": y1},
				{"kid": "k-ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x1, "y": y1},
				{"kid": "k-ambig", "kty": "EC", "crv": "P-256", "use": "sig", "alg": "ES256", "x": x2, "y": y2},
			},
		})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(jwksJSON)
		}))
		defer srv.Close()

		now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "aud-r70",
			AdminEmails: ParseAdminEmails("admin@example.test"),
			JWKURL:      srv.URL,
		})
		v.now = func() time.Time { return now }

		// Ambiguous kid must fail with ErrIAPUnknownKey.
		ambigTok := r70SignRawJWT(t, key1,
			`{"alg":"ES256","kid":"k-ambig"}`,
			`{"iss":"https://cloud.google.com/iap","aud":"aud-r70","email":"admin@example.test","sub":"1","iat":`+
				jsonInt(now.Unix())+`,"exp":`+jsonInt(now.Add(time.Minute).Unix())+`}`,
		)
		if _, err := v.VerifyToken(context.Background(), ambigTok, now); !errors.Is(err, ErrIAPUnknownKey) {
			t.Fatalf("ambiguous kid err = %v, want ErrIAPUnknownKey", err)
		}

		// Valid token with k-good succeeds.
		validHdr := `{"alg":"ES256","kid":"k-good"}`
		validPl := `{"iss":"https://cloud.google.com/iap","aud":"aud-r70","email":"admin@example.test","sub":"1","iat":` +
			jsonInt(now.Unix()) + `,"exp":` + jsonInt(now.Add(time.Minute).Unix()) + `}`
		validTok := r70SignRawJWT(t, key1, validHdr, validPl)
		if _, err := v.VerifyToken(context.Background(), validTok, now); err != nil {
			t.Fatalf("valid token rejected: %v", err)
		}

		// Non-canonical trailing bits in signature segment (64 bytes -> 86 base64url chars, len%4==2) must be rejected.
		parts := strings.Split(validTok, ".")
		malleableTok := parts[0] + "." + parts[1] + "." + r70MutateLastBase64Bits(t, parts[2])
		if _, err := v.VerifyToken(context.Background(), malleableTok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("malleable signature base64 err = %v, want ErrIAPInvalidToken", err)
		}

		// Duplicate claim key must be rejected.
		dupClaimTok := r70SignRawJWT(t, key1, validHdr,
			`{"iss":"https://cloud.google.com/iap","aud":"aud-r70","email":"other@example.test","email":"admin@example.test","sub":"1","iat":`+
				jsonInt(now.Unix())+`,"exp":`+jsonInt(now.Add(time.Minute).Unix())+`}`,
		)
		if _, err := v.VerifyToken(context.Background(), dupClaimTok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("duplicate claim JWT err = %v, want ErrIAPInvalidToken", err)
		}

		// Non-canonical claim key casing must be rejected.
		caseClaimTok := r70SignRawJWT(t, key1, validHdr,
			`{"ISS":"https://cloud.google.com/iap","aud":"aud-r70","email":"admin@example.test","sub":"1","iat":`+
				jsonInt(now.Unix())+`,"exp":`+jsonInt(now.Add(time.Minute).Unix())+`}`,
		)
		if _, err := v.VerifyToken(context.Background(), caseClaimTok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("non-canonical claim casing err = %v, want ErrIAPInvalidToken", err)
		}

		// Leading/embedded Unicode whitespace in email claim must be rejected.
		nbspClaimTok := r70SignRawJWT(t, key1, validHdr,
			`{"iss":"https://cloud.google.com/iap","aud":"aud-r70","email":"\u00a0admin@example.test","sub":"1","iat":`+
				jsonInt(now.Unix())+`,"exp":`+jsonInt(now.Add(time.Minute).Unix())+`}`,
		)
		if _, err := v.VerifyToken(context.Background(), nbspClaimTok, now); !errors.Is(err, ErrIAPInvalidToken) {
			t.Fatalf("NBSP email claim err = %v, want ErrIAPInvalidToken", err)
		}

		// Nil receiver matchesAudience fails closed.
		var nilV *IAPVerifier
		if nilV.matchesAudience("aud-r70") {
			t.Fatal("nilV.matchesAudience must be false")
		}
	})

	t.Run("oauth_nonce_and_cookie_strictness_and_key_isolation", func(t *testing.T) {
		masterKey := []byte("0123456789abcdef0123456789abcdef")
		oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
			ClientID:     "cid-r70",
			ClientSecret: "dummy-secret-r70",
			AuthURL:      "  https://auth.example.test/authorize  ",
			TokenURL:     "  https://auth.example.test/token  ",
			UserInfoURL:  "  https://auth.example.test/userinfo  ",
			RevokeURL:    "  https://auth.example.test/revoke  ",
			CookieKey:    masterKey,
		})
		if err != nil {
			t.Fatalf("NewGoogleOAuth: %v", err)
		}
		if oauth.cfg.AuthURL != "https://auth.example.test/authorize" {
			t.Fatalf("AuthURL not trimmed: %q", oauth.cfg.AuthURL)
		}
		// Mutating caller's masterKey slice must not affect sealed cookies or retained config.
		for i := range masterKey {
			masterKey[i] = 0xff
		}
		if oauth.cfg.CookieKey != nil {
			t.Fatal("GoogleOAuth retained reference to mutable CookieKey slice")
		}

		// Empty expectedNonce must always fail.
		idTok := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"n1"}`)) + ".s"
		if err := verifyIDTokenNonce(idTok, ""); err == nil {
			t.Fatal("verifyIDTokenNonce accepted empty expectedNonce")
		}
		// Duplicate nonce key must fail.
		dupNonceTok := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"bad","nonce":"n1"}`)) + ".s"
		if err := verifyIDTokenNonce(dupNonceTok, "n1"); err == nil {
			t.Fatal("verifyIDTokenNonce accepted duplicate nonce keys")
		}
		// Non-canonical Nonce casing must fail.
		caseNonceTok := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"Nonce":"n1"}`)) + ".s"
		if err := verifyIDTokenNonce(caseNonceTok, "n1"); err == nil {
			t.Fatal("verifyIDTokenNonce accepted non-canonical Nonce key casing")
		}
		// Malleable trailing bits in base64url payload (`{"nonce":"ab"}` = 14 bytes, len%4==3 -> 19 chars, 2 unused bits).
		shortPl := base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"ab"}`))
		mutatedNonceTok := "h." + r70MutateLastBase64Bits(t, shortPl) + ".s"
		if err := verifyIDTokenNonce(mutatedNonceTok, "ab"); err == nil {
			t.Fatal("verifyIDTokenNonce accepted non-canonical base64url trailing bits")
		}

		// Truncated ciphertext shorter than nonce+overhead must fail cleanly.
		shortCookie := base64.RawURLEncoding.EncodeToString(make([]byte, oauth.aead.NonceSize()+oauth.aead.Overhead()-1))
		var dst map[string]any
		if err := oauth.openJSONWithAAD(shortCookie, &dst, oauthAADSession); err == nil {
			t.Fatal("openJSONWithAAD accepted ciphertext shorter than nonce+tag")
		}

		// fetchUserEmail rejects duplicate keys in userinfo JSON.
		uiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"email":"other@example.test","email":"host@example.test","email_verified":true}`))
		}))
		defer uiSrv.Close()
		oauth.cfg.UserInfoURL = uiSrv.URL
		if _, err := oauth.fetchUserEmail(context.Background(), "dummy-token-r70"); err == nil {
			t.Fatal("fetchUserEmail accepted duplicate email key")
		}
	})
}

func TestAuthHardenR70ConcurrentRace(t *testing.T) {
	s, err := NewSigner("dummy-race-secret-r70")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	oauth, err := NewGoogleOAuth(GoogleOAuthConfig{
		ClientID:     "cid-r70",
		ClientSecret: "dummy-secret-r70",
		CookieKey:    s.KeyMaterial(),
	})
	if err != nil {
		t.Fatalf("NewGoogleOAuth: %v", err)
	}
	admins := ParseAdminEmails("admin@example.test")
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r70",
		AdminEmails:       admins,
		ProxySharedSecret: s.KeyMaterial(),
	})

	now := time.Now().UTC()
	tok := s.SignHostWithTTL("ROOM70", time.Minute)
	idTok := "h." + base64.RawURLEncoding.EncodeToString([]byte(`{"nonce":"race-nonce"}`)) + ".s"
	sealed, err := oauth.sealJSONWithAAD(GoogleOAuthSession{
		Email:       "host@example.test",
		AccessToken: "dummy-token-r70",
		ExpiresAt:   now.Add(time.Hour).Unix(),
	}, oauthAADSession)
	if err != nil {
		t.Fatalf("sealJSONWithAAD: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				if _, _, ok := s.VerifyAt(tok, "room70", now); !ok {
					t.Errorf("VerifyAt failed")
				}
				if _, _, ok := s.VerifyAt(tok, "\u017foom70", now); ok {
					t.Errorf("VerifyAt accepted Unicode confusable room")
				}
				if !v.IsAllowedEmail("ADMIN@EXAMPLE.TEST") || v.IsAllowedEmail("\u212a@example.test") {
					t.Errorf("IsAllowedEmail mismatch")
				}
				if err := verifyIDTokenNonce(idTok, "race-nonce"); err != nil {
					t.Errorf("verifyIDTokenNonce failed: %v", err)
				}
				req := httptest.NewRequest(http.MethodGet, "https://host.example.test/", nil)
				req.AddCookie(&http.Cookie{Name: GoogleOAuthCookieName, Value: sealed})
				if _, ok := oauth.ReadSession(req); !ok {
					t.Errorf("ReadSession failed")
				}
			}
		}()
	}
	wg.Wait()
}

func jsonInt(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
