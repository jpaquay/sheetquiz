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
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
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

var (
	iapHeaderCanonicalKeys = []string{"alg", "kid", "crit"}
	iapClaimsCanonicalKeys = []string{"iss", "aud", "sub", "email", "exp", "iat", "nbf"}
)

// ParseAdminEmails parses a comma-separated list of admin email addresses into a lowercase lookup set.
func ParseAdminEmails(raw string) map[string]struct{} {
	out := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		email := asciiToLower(strings.TrimSpace(part))
		if email != "" && !hasUnsafeHeaderRune(email) && !strings.ContainsFunc(email, unicode.IsSpace) {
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
	if strings.TrimSpace(cfg.JWKURL) == "" {
		cfg.JWKURL = DefaultIAPJWKURL
	}
	if len(cfg.AdminEmails) > 0 {
		adminCopy := make(map[string]struct{}, len(cfg.AdminEmails))
		for raw := range cfg.AdminEmails {
			if email := asciiToLower(strings.TrimSpace(raw)); email != "" && !hasUnsafeHeaderRune(email) && !strings.ContainsFunc(email, unicode.IsSpace) {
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
	if len(secret) == 0 || len(iapJWT) > maxIAPTokenLen || strings.TrimSpace(iapJWT) == "" || strings.ContainsFunc(iapJWT, unicode.IsSpace) || hasUnsafeHeaderRune(iapJWT) {
		return ""
	}
	unixNow := now.UTC().Unix()
	if unixNow <= 0 {
		return ""
	}
	proxyKey := DeriveSubkey(secret, subkeyLabelProxyHMAC)
	ts := strconv.FormatInt(unixNow, 10)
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
	if iapJWT == "" || proxyAuth == "" || strings.ContainsFunc(iapJWT, unicode.IsSpace) || hasUnsafeHeaderRune(iapJWT) {
		return false
	}
	parts := strings.Split(proxyAuth, ".")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != sha256.Size*2 {
		return false
	}
	ts, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || ts <= 0 || strconv.FormatInt(ts, 10) != parts[0] {
		return false
	}
	unixNow := now.UTC().Unix()
	if unixNow <= 0 {
		return false
	}
	if ts > unixNow {
		if ts-unixNow > proxyAuthMaxSkewSec {
			return false
		}
	} else if unixNow-ts > proxyAuthMaxSkewSec {
		return false
	}
	if !isLowerHex(parts[1]) {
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

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func hasUnsafeHeaderRune(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func singleHeaderValue(h http.Header, name string) (val string, ok bool) {
	if h == nil {
		return "", true
	}
	for _, raw := range h.Values(name) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if val != "" {
			return "", false
		}
		val = trimmed
	}
	return val, true
}

func isExpiredWithSkew(exp, unixNow, skew int64) bool {
	if unixNow < math.MinInt64+skew {
		return false
	}
	return exp <= unixNow-skew
}

func isFutureWithSkew(ts, unixNow, skew int64) bool {
	if unixNow > math.MaxInt64-skew {
		return false
	}
	return ts > unixNow+skew
}

func proxyAssertionMessage(ts, iapJWT string) string {
	jwtSum := sha256.Sum256([]byte(iapJWT))
	return ts + "\n" + hex.EncodeToString(jwtSum[:])
}

func (v *IAPVerifier) currentTime() time.Time {
	if v != nil && v.now != nil {
		return v.now().UTC()
	}
	return time.Now().UTC()
}

// Required reports whether admin endpoints require IAP verification.
func (v *IAPVerifier) Required() bool {
	if v == nil {
		return false
	}
	return v.cfg.Required
}

// IsAllowedEmail reports whether email is explicitly present in the configured admin allowlist.
func (v *IAPVerifier) IsAllowedEmail(email string) bool {
	if v == nil {
		return false
	}
	clean := asciiToLower(strings.TrimSpace(email))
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
	if v == nil {
		return nil, ErrIAPInvalidToken
	}
	now := v.currentTime()
	token, ok := singleHeaderValue(r.Header, IAPAssertionHeader)
	if !ok {
		return nil, ErrIAPInvalidToken
	}
	if token != "" {
		return v.VerifyToken(ctx, token, now)
	}

	if len(v.proxyKey) > 0 {
		proxiedJWT, okJWT := singleHeaderValue(r.Header, ProxyIAPAssertionHeader)
		proxyAuth, okAuth := singleHeaderValue(r.Header, ProxyAuthHeader)
		if !okJWT || !okAuth {
			return nil, ErrIAPInvalidProxyAuth
		}
		if proxiedJWT != "" && proxyAuth != "" {
			if !verifyProxyAssertionWithKey(v.proxyKey, proxiedJWT, proxyAuth, now) {
				return nil, ErrIAPInvalidProxyAuth
			}
			return v.VerifyToken(ctx, proxiedJWT, now)
		}
	}

	return nil, ErrIAPMissingHeader
}

// VerifyToken cryptographically verifies a raw ES256 IAP JWT assertion.
func (v *IAPVerifier) VerifyToken(ctx context.Context, token string, now time.Time) (*IAPIdentity, error) {
	if v == nil {
		return nil, ErrIAPInvalidToken
	}
	if len(token) == 0 || len(token) > maxIAPTokenLen || strings.ContainsFunc(token, unicode.IsSpace) || hasUnsafeHeaderRune(token) {
		return nil, ErrIAPInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrIAPInvalidToken
	}

	headerBytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[0])
	if err != nil {
		return nil, ErrIAPInvalidToken
	}
	var header struct {
		Alg  string   `json:"alg"`
		Kid  string   `json:"kid"`
		Crit []string `json:"crit"`
	}
	if err := decodeStrictJSONObject(headerBytes, iapHeaderCanonicalKeys, &header); err != nil ||
		header.Alg != "ES256" ||
		header.Kid == "" ||
		len(header.Kid) > maxIAPKidLen ||
		len(header.Crit) > 0 ||
		hasUnsafeHeaderRune(header.Kid) ||
		strings.ContainsFunc(header.Kid, unicode.IsSpace) {
		return nil, ErrIAPInvalidToken
	}

	pubKey, err := v.getKey(ctx, header.Kid)
	if err != nil {
		return nil, err
	}

	sigBytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[2])
	if err != nil || len(sigBytes) != 64 {
		return nil, ErrIAPInvalidToken
	}
	rInt := new(big.Int).SetBytes(sigBytes[:32])
	sInt := new(big.Int).SetBytes(sigBytes[32:])

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pubKey, digest[:], rInt, sInt) {
		return nil, ErrIAPInvalidToken
	}

	payloadBytes, err := base64.RawURLEncoding.Strict().DecodeString(parts[1])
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
	if err := decodeStrictJSONObject(payloadBytes, iapClaimsCanonicalKeys, &claims); err != nil {
		return nil, ErrIAPInvalidToken
	}

	if claims.Iss != iapIssuer {
		return nil, ErrIAPInvalidToken
	}
	if !v.matchesAudience(claims.Aud) {
		return nil, ErrIAPInvalidAudience
	}
	// Allow 30s clock skew on exp/iat/nbf and require valid iat/nbf/exp bounds.
	unixNow := now.UTC().Unix()
	if claims.Exp <= 0 || isExpiredWithSkew(claims.Exp, unixNow, 30) || claims.Iat <= 0 || isFutureWithSkew(claims.Iat, unixNow, 30) || claims.Exp <= claims.Iat {
		return nil, ErrIAPInvalidToken
	}
	if claims.Nbf < 0 || (claims.Nbf > 0 && (isFutureWithSkew(claims.Nbf, unixNow, 30) || claims.Nbf >= claims.Exp)) {
		return nil, ErrIAPInvalidToken
	}
	if hasUnsafeHeaderRune(claims.Email) || hasUnsafeHeaderRune(claims.Sub) {
		return nil, ErrIAPInvalidToken
	}

	email := asciiToLower(strings.Trim(claims.Email, " "))
	if strings.ContainsFunc(email, unicode.IsSpace) {
		return nil, ErrIAPInvalidToken
	}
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
	if v == nil || strings.TrimSpace(v.cfg.Audience) == "" {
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
	if v == nil {
		return nil, ErrIAPInvalidToken
	}
	now := v.currentTime()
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
func (v *IAPVerifier) refreshKeys(ctx context.Context) (err error) {
	if v == nil {
		return ErrIAPInvalidToken
	}
	if ctx == nil {
		ctx = context.Background()
	}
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

	now := v.currentTime()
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

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("fetch IAP JWKs panic: %v", r)
		}
		v.mu.Lock()
		v.lastRefreshErr = err
		v.mu.Unlock()

		v.refreshMu.Lock()
		if err == nil || hasKeys {
			v.lastRefreshAttempt = v.currentTime()
		}
		call.err = err
		v.inFlight = nil
		close(call.done)
		v.refreshMu.Unlock()
	}()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err = v.fetchAndStoreKeys(fetchCtx)
	cancel()

	return err
}

func (v *IAPVerifier) fetchAndStoreKeys(ctx context.Context) error {
	if v == nil || v.httpClient == nil {
		return errors.New("IAP verifier HTTP client not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKURL, nil)
	if err != nil {
		return err
	}
	resp, err := v.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("fetch IAP JWKs: %w", err)
	}
	if resp == nil {
		return errors.New("fetch IAP JWKs: empty response")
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
			Use string `json:"use"`
			Alg string `json:"alg"`
			X   string `json:"x"`
			Y   string `json:"y"`
		} `json:"keys"`
	}
	const maxIAPJWKBodyBytes = 1 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxIAPJWKBodyBytes+1))
	if err != nil {
		return fmt.Errorf("read IAP JWKs: %w", err)
	}
	if len(raw) > maxIAPJWKBodyBytes {
		return errors.New("IAP JWK response too large")
	}
	if err := json.Unmarshal(raw, &jwks); err != nil {
		return fmt.Errorf("decode IAP JWKs: %w", err)
	}

	parsed := make(map[string]*ecdsa.PublicKey, len(jwks.Keys))
	ambiguous := make(map[string]struct{})
	for _, k := range jwks.Keys {
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" || len(k.Kid) > maxIAPKidLen || hasUnsafeHeaderRune(k.Kid) || strings.ContainsFunc(k.Kid, unicode.IsSpace) {
			continue
		}
		if (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "ES256") {
			continue
		}
		if _, dup := ambiguous[k.Kid]; dup {
			continue
		}
		xBytes, err1 := base64.RawURLEncoding.Strict().DecodeString(k.X)
		yBytes, err2 := base64.RawURLEncoding.Strict().DecodeString(k.Y)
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
		if existing, exists := parsed[k.Kid]; exists {
			if existing.X.Cmp(pub.X) != 0 || existing.Y.Cmp(pub.Y) != 0 {
				delete(parsed, k.Kid)
				ambiguous[k.Kid] = struct{}{}
			}
			continue
		}
		parsed[k.Kid] = pub
	}
	if len(parsed) == 0 {
		return errors.New("IAP JWK set contained no valid P-256 keys")
	}

	v.mu.Lock()
	v.keys = parsed
	v.fetchedAt = v.currentTime()
	v.lastRefreshErr = nil
	v.mu.Unlock()
	return nil
}
