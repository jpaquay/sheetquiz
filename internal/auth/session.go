package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
	if s == nil {
		return ""
	}
	return s.SignHostWithTTL(roomCode, s.ttl)
}

// SignHostWithTTL generates a host session token scoped to roomCode that expires after ttl.
func (s *Signer) SignHostWithTTL(roomCode string, ttl time.Duration) string {
	if s == nil || len(s.sessionKey) == 0 {
		return ""
	}
	cleanRoom := asciiToUpper(strings.TrimSpace(roomCode))
	if cleanRoom == "" || hasInvalidTokenChars(cleanRoom) {
		return ""
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	exp := nowFn().UTC().Add(ttl).Unix()
	if exp <= 0 {
		return ""
	}
	payload := "h|" + cleanRoom + "|" + strconv.FormatInt(exp, 10)
	tok := payload + "|" + s.macHex(payload)
	if len(tok) > maxSessionTokenLen {
		return ""
	}
	return tok
}

// SignPlayer generates a player session token scoped to roomCode and playerID with an expiration claim.
func (s *Signer) SignPlayer(roomCode, playerID string) string {
	if s == nil {
		return ""
	}
	return s.SignPlayerWithTTL(roomCode, playerID, s.ttl)
}

// SignPlayerWithTTL generates a player session token scoped to roomCode and playerID that expires after ttl.
func (s *Signer) SignPlayerWithTTL(roomCode, playerID string, ttl time.Duration) string {
	if s == nil || len(s.sessionKey) == 0 {
		return ""
	}
	cleanRoom := asciiToUpper(strings.TrimSpace(roomCode))
	if cleanRoom == "" || hasInvalidTokenChars(cleanRoom) || playerID == "" || hasInvalidTokenChars(playerID) {
		return ""
	}
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	exp := nowFn().UTC().Add(ttl).Unix()
	if exp <= 0 {
		return ""
	}
	payload := "p|" + cleanRoom + "|" + playerID + "|" + strconv.FormatInt(exp, 10)
	tok := payload + "|" + s.macHex(payload)
	if len(tok) > maxSessionTokenLen {
		return ""
	}
	return tok
}

// Verify validates a token against expectedRoom at the current time and returns its role and playerID (empty for host).
func (s *Signer) Verify(token, expectedRoom string) (Role, string, bool) {
	if s == nil {
		return "", "", false
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return s.VerifyAt(token, expectedRoom, nowFn())
}

// VerifyAt validates a token against expectedRoom at now and enforces the embedded exp claim.
func (s *Signer) VerifyAt(token, expectedRoom string, now time.Time) (Role, string, bool) {
	if s == nil || len(s.sessionKey) == 0 {
		return "", "", false
	}
	if len(token) > maxSessionTokenLen || len(expectedRoom) > maxSessionTokenLen {
		return "", "", false
	}
	token = strings.TrimSpace(token)
	expectedRoom = asciiToUpper(strings.TrimSpace(expectedRoom))
	if token == "" || expectedRoom == "" || hasInvalidTokenChars(expectedRoom) {
		return "", "", false
	}

	unixNow := now.UTC().Unix()
	parts := strings.Split(token, "|")
	switch parts[0] {
	case "h":
		if len(parts) != 4 || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedRoom)) != 1 {
			return "", "", false
		}
		if !isASCIIDigits(parts[2]) {
			return "", "", false
		}
		exp, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || exp <= 0 || exp <= unixNow || strconv.FormatInt(exp, 10) != parts[2] {
			return "", "", false
		}
		payload := "h|" + parts[1] + "|" + parts[2]
		if !s.verifyMAC(payload, parts[3]) {
			return "", "", false
		}
		return RoleHost, "", true

	case "p":
		if len(parts) != 5 || subtle.ConstantTimeCompare([]byte(parts[1]), []byte(expectedRoom)) != 1 || parts[2] == "" || hasInvalidTokenChars(parts[2]) {
			return "", "", false
		}
		if !isASCIIDigits(parts[3]) {
			return "", "", false
		}
		exp, err := strconv.ParseInt(parts[3], 10, 64)
		if err != nil || exp <= 0 || exp <= unixNow || strconv.FormatInt(exp, 10) != parts[3] {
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

func hasInvalidTokenChars(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f || r == '|' || unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// asciiToUpper uppercases ASCII letters only so non-ASCII Unicode foldings
// (such as U+0131 -> 'I', U+017F -> 'S', U+00DF -> "SS") cannot alias ASCII rooms.
func asciiToUpper(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c - ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

// asciiToLower lowercases ASCII letters only so non-ASCII Unicode foldings
// (such as U+212A Kelvin sign -> 'k') cannot alias ASCII email allowlists.
func asciiToLower(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if b.Len() == 0 {
				b.Grow(len(s))
				b.WriteString(s[:i])
			}
			b.WriteByte(c + ('a' - 'A'))
		} else if b.Len() > 0 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return s
	}
	return b.String()
}

// decodeStrictJSONObject unmarshals a single UTF-8 JSON object into dst while rejecting
// duplicate top-level keys, trailing data, and non-canonical casing for canonicalKeys.
func decodeStrictJSONObject(data []byte, canonicalKeys []string, dst any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 JSON")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return errors.New("expected JSON object")
	}
	seen := make(map[string]struct{})
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := keyTok.(string)
		if !ok {
			return errors.New("expected JSON object key")
		}
		if _, dup := seen[key]; dup {
			return errors.New("duplicate JSON key")
		}
		for _, canon := range canonicalKeys {
			if key != canon && strings.EqualFold(key, canon) {
				return errors.New("non-canonical JSON key casing")
			}
		}
		seen[key] = struct{}{}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return err
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := endTok.(json.Delim); !ok || d != '}' {
		return errors.New("expected closing JSON brace")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("unexpected trailing JSON data")
	}
	return json.Unmarshal(data, dst)
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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
	if w == nil {
		return
	}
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
	if s == nil || len(s.secret) == 0 {
		return nil
	}
	return DeriveSubkey(s.secret, subkeyLabelKeyMaterial)
}

func (s *Signer) macHex(payload string) string {
	if s == nil || len(s.sessionKey) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, s.sessionKey)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Signer) verifyMAC(payload, sigHex string) bool {
	if s == nil || len(s.sessionKey) == 0 {
		return false
	}
	if len(sigHex) != sha256.Size*2 || !isLowerHex(sigHex) {
		return false
	}
	got, err := hex.DecodeString(sigHex)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	expected := hmac.New(sha256.New, s.sessionKey)
	_, _ = expected.Write([]byte(payload))
	return hmac.Equal(got, expected.Sum(nil))
}
