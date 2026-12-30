package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// IAPAssertionHeader is injected by Google Cloud Identity-Aware Proxy on authenticated requests.
	IAPAssertionHeader = "X-Goog-IAP-JWT-Assertion"
	// ProxyIAPAssertionHeader carries the raw Google ES256 IAP JWT from sheetquiz-host to upstream sheetquiz.
	ProxyIAPAssertionHeader = "X-SheetQuiz-IAP-Assertion"
	// ProxyAuthHeader carries the HMAC-SHA256 attestation proving ProxyIAPAssertionHeader came from sheetquiz-host.
	ProxyAuthHeader = "X-SheetQuiz-Proxy-Auth"
	// DefaultIAPJWKURL hosts Google's ES256 public keys for verifying IAP JWT assertions.
	DefaultIAPJWKURL = "https://www.gstatic.com/iap/verify/public_key-jwk"
	// DefaultHostAdminEmails is empty by default so IAP fails closed unless IAP_ADMIN_EMAILS is configured.
	DefaultHostAdminEmails = ""
	iapIssuer              = "https://cloud.google.com/iap"
	proxyAuthMaxSkewSec    = 60
	maxIAPTokenLen         = 8192
	maxIAPKidLen           = 128
	maxProxyAuthLen        = 128
	jwkCacheTTL            = time.Hour
	jwkRefreshCooldown     = 60 * time.Second
)

var (
	ErrIAPMissingHeader    = errors.New("missing IAP authentication assertion")
	ErrIAPUnauthorized     = errors.New("IAP user is not in admin allowlist")
	ErrIAPInvalidToken     = errors.New("invalid IAP JWT assertion")
	ErrIAPUnknownKey       = errors.New("unknown IAP signing key id")
	ErrIAPInvalidAudience  = errors.New("IAP JWT audience mismatch")
	ErrIAPInvalidProxyAuth = errors.New("invalid IAP proxy attestation")
)

// IAPConfig configures optional Google Cloud Identity-Aware Proxy verification for admin endpoints.
type IAPConfig struct {
	Required          bool
	Audience          string // Single audience or comma-separated list of allowed JWT audiences.
	AdminEmails       map[string]struct{}
	JWKURL            string
	ProxySharedSecret []byte
}

// ParseAdminEmails parses a comma-separated list of admin email addresses into a lowercase lookup set.
func ParseAdminEmails(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		email := strings.ToLower(strings.TrimSpace(part))
		if email != "" {
			out[email] = struct{}{}
		}
	}
	return out
}

// IAPIdentity holds the verified identity extracted from an IAP JWT.
type IAPIdentity struct {
	Email   string `json:"email"`
	Subject string `json:"subject"`
	IsAdmin bool   `json:"is_admin"`
}

type jwkRefreshCall struct {
	done chan struct{}
	err  error
}

// IAPVerifier verifies ES256 X-Goog-IAP-JWT-Assertion headers using Google's published JWK set.
type IAPVerifier struct {
	cfg             IAPConfig
	proxyKey        []byte
	httpClient      *http.Client
	refreshCooldown time.Duration
	now             func() time.Time

	mu             sync.RWMutex
	keys           map[string]*ecdsa.PublicKey
	fetchedAt      time.Time
	lastRefreshErr error

	refreshMu          sync.Mutex
	inFlight           *jwkRefreshCall
	lastRefreshAttempt time.Time
}

// NewIAPVerifier constructs an IAPVerifier with a 1-hour JWK cache and 60s refresh cooldown.
func NewIAPVerifier(cfg IAPConfig) *IAPVerifier {
	if cfg.JWKURL == "" {
		cfg.JWKURL = DefaultIAPJWKURL
	}
	if len(cfg.AdminEmails) > 0 {
		adminCopy := make(map[string]struct{}, len(cfg.AdminEmails))
		for raw := range cfg.AdminEmails {
			if email := strings.ToLower(strings.TrimSpace(raw)); email != "" {
				adminCopy[email] = struct{}{}
			}
		}
		cfg.AdminEmails = adminCopy
	}
	var proxyKey []byte
	if len(cfg.ProxySharedSecret) > 0 {
		copied := make([]byte, len(cfg.ProxySharedSecret))
		copy(copied, cfg.ProxySharedSecret)
		cfg.ProxySharedSecret = copied
		proxyKey = DeriveSubkey(copied, subkeyLabelProxyHMAC)
	}
	return &IAPVerifier{
		cfg:      cfg,
		proxyKey: proxyKey,
		httpClient: &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		refreshCooldown: jwkRefreshCooldown,
		now:             time.Now,
		keys:            make(map[string]*ecdsa.PublicKey),
	}
}

// SignProxyAssertion signs an HMAC-SHA256 attestation binding now's Unix timestamp and the SHA-256 of iapJWT.
// Format: "<unix_ts>.<hex_hmac_sha256(key=proxySubkey(secret), msg=ts+\n+sha256hex(iapJWT))>".
func SignProxyAssertion(secret []byte, iapJWT string, now time.Time) string {
	if len(secret) == 0 || strings.TrimSpace(iapJWT) == "" {
		return ""
	}
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	ts := strconv.FormatInt(now.UTC().Unix(), 10)
	msg := proxyAssertionMessage(ts, iapJWT)
	mac := hmac.New(sha256.New, proxyKey)
	_, _ = mac.Write([]byte(msg))
	return ts + "." + hex.EncodeToString(mac.Sum(nil))
}

// VerifyProxyAssertion verifies an HMAC-SHA256 proxy attestation produced by SignProxyAssertion within +-60s skew.
func VerifyProxyAssertion(secret []byte, iapJWT, proxyAuth string, now time.Time) bool {
	if len(secret) == 0 {
		return false
	}
	return verifyProxyAssertionWithKey(DeriveSubkey(secret, subkeyLabelProxyHMAC), iapJWT, proxyAuth, now)
}

func verifyProxyAssertionWithKey(proxyKey []byte, iapJWT, proxyAuth string, now time.Time) bool {
	if len(proxyKey) == 0 || len(iapJWT) > maxIAPTokenLen || len(proxyAuth) > maxProxyAuthLen {
		return false
	}
	iapJWT = strings.TrimSpace(iapJWT)
	proxyAuth = strings.TrimSpace(proxyAuth)
	if iapJWT == "" || proxyAuth == "" {
		return false
	}
	parts := strings.Split(proxyAuth, ".")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != sha256.Size*2 {
		return false
	}
	ts, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || ts <= 0 {
		return false
	}
	diff := now.UTC().Unix() - ts
	if diff < -proxyAuthMaxSkewSec || diff > proxyAuthMaxSkewSec {
		return false
	}
	gotMAC, err := hex.DecodeString(parts[1])
	if err != nil || len(gotMAC) != sha256.Size {
		return false
	}
	expected := hmac.New(sha256.New, proxyKey)
	_, _ = expected.Write([]byte(proxyAssertionMessage(parts[0], iapJWT)))
	return hmac.Equal(gotMAC, expected.Sum(nil))
}

func proxyAssertionMessage(ts, iapJWT string) string {
	jwtSum := sha256.Sum256([]byte(iapJWT))
	return ts + "\n" + hex.EncodeToString(jwtSum[:])
}

// Required reports whether admin endpoints require IAP verification.
func (v *IAPVerifier) Required() bool {
	return v.cfg.Required
}

// IsAllowedEmail reports whether email is explicitly present in the configured admin allowlist.
func (v *IAPVerifier) IsAllowedEmail(email string) bool {
	clean := strings.ToLower(strings.TrimSpace(email))
	if clean == "" || len(v.cfg.AdminEmails) == 0 {
		return false
	}
	_, ok := v.cfg.AdminEmails[clean]
	return ok
}

// VerifyRequest extracts and verifies the IAP identity from r.
func (v *IAPVerifier) VerifyRequest(ctx context.Context, r *http.Request) (*IAPIdentity, error) {
	if r == nil {
		return nil, ErrIAPMissingHeader
	}
	now := v.now().UTC()
	if token := strings.TrimSpace(r.Header.Get(IAPAssertionHeader)); token != "" {
		return v.VerifyToken(ctx, token, now)
	}

	proxiedJWT := strings.TrimSpace(r.Header.Get(ProxyIAPAssertionHeader))
	proxyAuth := strings.TrimSpace(r.Header.Get(ProxyAuthHeader))
	if len(v.proxyKey) > 0 && proxiedJWT != "" && proxyAuth != "" {
		if !verifyProxyAssertionWithKey(v.proxyKey, proxiedJWT, proxyAuth, now) {
			return nil, ErrIAPInvalidProxyAuth
		}
		return v.VerifyToken(ctx, proxiedJWT, now)
	}

	return nil, ErrIAPMissingHeader
}

// VerifyToken cryptographically verifies a raw ES256 IAP JWT assertion.
func (v *IAPVerifier) VerifyToken(ctx context.Context, token string, now time.Time) (*IAPIdentity, error) {
	if len(token) == 0 || len(token) > maxIAPTokenLen || strings.ContainsAny(token, " \t\r\n") {
		return nil, ErrIAPInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrIAPInvalidToken
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrIAPInvalidToken
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil || header.Alg != "ES256" || header.Kid == "" || len(header.Kid) > maxIAPKidLen {
		return nil, ErrIAPInvalidToken
	}

	pubKey, err := v.getKey(ctx, header.Kid)
	if err != nil {
		return nil, err
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		return nil, ErrIAPInvalidToken
	}
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pubKey, digest[:], rInt, sInt) {
		return nil, ErrIAPInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrIAPInvalidToken
	}
	var claims struct {
		Iss   string `json:"iss"`
		Aud   string `json:"aud"`
		Sub   string `json:"sub"`
		Email string `json:"email"`
		Exp   int64  `json:"exp"`
		Iat   int64  `json:"iat"`
		Nbf   int64  `json:"nbf"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, ErrIAPInvalidToken
	}

	if claims.Iss != iapIssuer {
		return nil, ErrIAPInvalidToken
	}
	if !v.matchesAudience(claims.Aud) {
		return nil, ErrIAPInvalidAudience
	}
	// Allow 30s clock skew on exp/iat/nbf and require valid iat/exp bounds.
	unixNow := now.Unix()
	if claims.Exp <= 0 || claims.Exp <= unixNow-30 || claims.Iat <= 0 || claims.Iat > unixNow+30 || claims.Exp <= claims.Iat {
		return nil, ErrIAPInvalidToken
	}
	if claims.Nbf < 0 || (claims.Nbf > 0 && claims.Nbf > unixNow+30) {
		return nil, ErrIAPInvalidToken
	}

	email := strings.ToLower(strings.TrimSpace(claims.Email))
	if !v.IsAllowedEmail(email) {
		return &IAPIdentity{Email: email, Subject: claims.Sub, IsAdmin: false}, ErrIAPUnauthorized
	}

	return &IAPIdentity{
		Email:   email,
		Subject: claims.Sub,
		IsAdmin: true,
	}, nil
}

func (v *IAPVerifier) matchesAudience(got string) bool {
	// Fail closed when IAP_AUDIENCE is empty so JWTs from arbitrary GCP projects are never accepted.
	if strings.TrimSpace(v.cfg.Audience) == "" {
		return false
	}
	matched := 0
	for _, part := range strings.Split(v.cfg.Audience, ",") {
		if aud := strings.TrimSpace(part); aud != "" {
			matched |= subtle.ConstantTimeCompare([]byte(got), []byte(aud))
		}
	}
	return matched == 1
}

func (v *IAPVerifier) getKey(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	now := v.now().UTC()
	v.mu.RLock()
	key, ok := v.keys[kid]
	fresh := !v.fetchedAt.IsZero() && now.Sub(v.fetchedAt) < jwkCacheTTL
	v.mu.RUnlock()

	if ok && fresh {
		return key, nil
	}

	if err := v.refreshKeys(ctx); err != nil {
		// Fall back to cached key if present on transient network failure.
		if ok {
			return key, nil
		}
		return nil, err
	}

	v.mu.RLock()
	key, ok = v.keys[kid]
	lastErr := v.lastRefreshErr
	hasKeys := len(v.keys) > 0
	v.mu.RUnlock()
	if !ok {
		if !hasKeys && lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrIAPUnknownKey
	}
	return key, nil
}

// refreshKeys coalesces concurrent JWK fetches via singleflight and enforces a 60s cooldown
// so repeated unknown-kid requests cannot trigger outbound JWK fetch storms.
func (v *IAPVerifier) refreshKeys(ctx context.Context) error {
	v.refreshMu.Lock()
	if call := v.inFlight; call != nil {
		v.refreshMu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	now := v.now().UTC()
	v.mu.RLock()
	hasKeys := len(v.keys) > 0
	v.mu.RUnlock()
	if hasKeys && !v.lastRefreshAttempt.IsZero() && now.Sub(v.lastRefreshAttempt) < v.refreshCooldown {
		v.refreshMu.Unlock()
		return nil
	}
	if err := ctx.Err(); err != nil {
		v.refreshMu.Unlock()
		return err
	}

	call := &jwkRefreshCall{done: make(chan struct{})}
	v.inFlight = call
	v.refreshMu.Unlock()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := v.fetchAndStoreKeys(fetchCtx)
	cancel()

	v.mu.Lock()
	v.lastRefreshErr = err
	v.mu.Unlock()

	v.refreshMu.Lock()
	if err == nil || hasKeys {
		v.lastRefreshAttempt = v.now().UTC()
	}
	call.err = err
	v.inFlight = nil
	close(call.done)
	v.refreshMu.Unlock()

	return err
}

func (v *IAPVerifier) fetchAndStoreKeys(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch IAP JWKs: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch IAP JWKs status %d", resp.StatusCode)
	}

	var jwks struct {
		Keys []struct {
			Kid string `json:"kid"`
			Kty string `json:"kty"`
			Crv string `json:"crv"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&jwks); err != nil {
		return fmt.Errorf("decode IAP JWKs: %w", err)
	}

	parsed := make(map[string]*ecdsa.PublicKey, len(jwks.Keys))
	for _, k := range jwks.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" {
			continue
		}
		xBytes, err1 := base64.RawURLEncoding.DecodeString(k.X)
		yBytes, err2 := base64.RawURLEncoding.DecodeString(k.Y)
		if err1 != nil || err2 != nil || len(xBytes) == 0 || len(xBytes) > 32 || len(yBytes) == 0 || len(yBytes) > 32 {
			continue
		}
		pub := &ecdsa.PublicKey{
			Curve: elliptic.P256(),
			X:     new(big.Int).SetBytes(xBytes),
			Y:     new(big.Int).SetBytes(yBytes),
		}
		if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
			continue
		}
		parsed[k.Kid] = pub
	}
	if len(parsed) == 0 {
		return errors.New("IAP JWK set contained no valid P-256 keys")
	}

	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = v.now().UTC()
	v.lastRefreshErr = nil
	v.mu.Unlock()
	return nil
}
