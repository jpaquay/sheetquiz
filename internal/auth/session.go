package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	HostCookieName     = "sq_host"
	PlayerCookieName   = "sq_player"
	DefaultSessionTTL  = 24 * time.Hour
	maxSessionTokenLen = 512

	subkeyLabelSessionHMAC = "sheetquiz:v1:session-hmac"
	subkeyLabelProxyHMAC   = "sheetquiz:v1:proxy-hmac"
	subkeyLabelOAuthAESGCM = "sheetquiz:v1:oauth-aes-gcm"
	subkeyLabelKeyMaterial = "sheetquiz:v1:key-material"
)

// DeriveSubkey derives a 32-byte domain-separated subkey from master using HKDF-SHA256 (RFC 5869).
func DeriveSubkey(master []byte, label string) []byte {
	extract := hmac.New(sha256.New, []byte(label))
	_, _ = extract.Write(master)
	prk := extract.Sum(nil)

	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write([]byte(label))
	_, _ = expand.Write([]byte{0x01})
	return expand.Sum(nil)
}

type Role string

const (
	RoleHost   Role = "host"
	RolePlayer Role = "player"
)

// Signer creates and verifies HMAC-SHA256 signed session tokens for hosts and players.
type Signer struct {
	secret     []byte
	sessionKey []byte
	ttl        time.Duration
	now        func() time.Time
}

// NewSigner initializes a Signer from secret, or generates an ephemeral 32-byte key if empty.
func NewSigner(secret string) (*Signer, error) {
	var raw []byte
	if secret != "" {
		raw = []byte(secret)
	} else {
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			return nil, fmt.Errorf("generate session secret: %w", err)
		}
		raw = buf
	}
	return &Signer{
		secret:     raw,
		sessionKey: DeriveSubkey(raw, subkeyLabelSessionHMAC),
		ttl:        DefaultSessionTTL,
		now:        time.Now,
	}, nil
}

// SignHost generates a host session token scoped to roomCode with an expiration claim.
func (s *Signer) SignHost(roomCode string) string {
	return s.SignHostWithTTL(roomCode, s.ttl)
}

// SignHostWithTTL generates a host session token scoped to roomCode that expires after ttl.
func (s *Signer) SignHostWithTTL(roomCode string, ttl time.Duration) string {
	cleanRoom := strings.ToUpper(strings.TrimSpace(roomCode))
	if cleanRoom == "" || strings.Contains(cleanRoom, "|") {
		return ""
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	exp := s.now().UTC().Add(ttl).Unix()
	payload := "h|" + cleanRoom + "|" + strconv.FormatInt(exp, 10)
	return payload + "|" + s.macHex(payload)
}

// SignPlayer generates a player session token scoped to roomCode and playerID with an expiration claim.
func (s *Signer) SignPlayer(roomCode, playerID string) string {
	return s.SignPlayerWithTTL(roomCode, playerID, s.ttl)
}

// SignPlayerWithTTL generates a player session token scoped to roomCode and playerID that expires after ttl.
func (s *Signer) SignPlayerWithTTL(roomCode, playerID string, ttl time.Duration) string {
	cleanRoom := strings.ToUpper(strings.TrimSpace(roomCode))
	if cleanRoom == "" || strings.Contains(cleanRoom, "|") || strings.Contains(playerID, "|") || strings.TrimSpace(playerID) == "" {
		return ""
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	exp := s.now().UTC().Add(ttl).Unix()
	payload := "p|" + cleanRoom + "|" + playerID + "|" + strconv.FormatInt(exp, 10)
	return payload + "|" + s.macHex(payload)
}

// Verify validates a token against expectedRoom at the current time and returns its role and playerID (empty for host).
func (s *Signer) Verify(token, expectedRoom string) (Role, string, bool) {
	return s.VerifyAt(token, expectedRoom, s.now())
}

// VerifyAt validates a token against expectedRoom at now and enforces the embedded exp claim.
func (s *Signer) VerifyAt(token, expectedRoom string, now time.Time) (Role, string, bool) {
	token = strings.TrimSpace(token)
	expectedRoom = strings.ToUpper(strings.TrimSpace(expectedRoom))
	if token == "" || len(token) > maxSessionTokenLen || expectedRoom == "" {
		return "", "", false
	}

	unixNow := now.UTC().Unix()
	parts := strings.Split(token, "|")
	switch parts[0] {
	case "h":
		if len(parts) != 4 || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedRoom)) != 1 {
			return "", "", false
		}
		exp, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || exp <= 0 || exp <= unixNow {
			return "", "", false
		}
		payload := "h|" + parts[1] + "|" + parts[2]
		if !s.verifyMAC(payload, parts[3]) {
			return "", "", false
		}
		return RoleHost, "", true

	case "p":
		if len(parts) != 5 || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedRoom)) != 1 || strings.TrimSpace(parts[2]) == "" {
			return "", "", false
		}
		exp, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || exp <= 0 || exp <= unixNow {
			return "", "", false
		}
		payload := "p|" + parts[1] + "|" + parts[2] + "|" + parts[3]
		if !s.verifyMAC(payload, parts[4]) {
			return "", "", false
		}
		return RolePlayer, parts[2], true

	default:
		return "", "", false
	}
}

// SetHostCookie writes the signed host token as an HttpOnly SameSite=Lax cookie.
func SetHostCookie(w http.ResponseWriter, r *http.Request, token string) {
	setCookie(w, r, HostCookieName, token)
}

// SetPlayerCookie writes the signed player token as an HttpOnly SameSite=Lax cookie.
func SetPlayerCookie(w http.ResponseWriter, r *http.Request, token string) {
	setCookie(w, r, PlayerCookieName, token)
}

func setCookie(w http.ResponseWriter, r *http.Request, name, value string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   86400,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   IsHTTPS(r),
	})
}

var _, trustedCGNATCIDR, _ = net.ParseCIDR("100.64.0.0/10")

// IsTrustedProxyAddr reports whether remoteAddr belongs to a local, private,
// link-local, or Cloud Run/CGNAT reverse proxy hop whose X-Forwarded-* headers may be trusted.
func IsTrustedProxyAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr))
	if err != nil {
		host = strings.TrimSpace(remoteAddr)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || trustedCGNATCIDR.Contains(ip)
}

// IsHTTPS detects HTTPS directly or via trusted reverse-proxy headers.
func IsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	if r.RemoteAddr != "" && !IsTrustedProxyAddr(r.RemoteAddr) {
		return false
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.Index(proto, ","); idx != -1 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

// KeyMaterial returns a 32-byte domain-separated key derived from the signer secret.
// Callers passing this to proxy HMAC or OAuth AES-GCM further derive purpose-specific subkeys.
func (s *Signer) KeyMaterial() []byte {
	return DeriveSubkey(s.secret, subkeyLabelKeyMaterial)
}

func (s *Signer) macHex(payload string) string {
	mac := hmac.New(sha256.New, s.sessionKey)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Signer) verifyMAC(payload, sigHex string) bool {
	got, err := hex.DecodeString(sigHex)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	expected := hmac.New(sha256.New, s.sessionKey)
	_, _ = expected.Write([]byte(payload))
	return hmac.Equal(got, expected.Sum(nil))
}
