package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
)

const (
	HostCookieName   = "sq_host"
	PlayerCookieName = "sq_player"
)

type Role string

const (
	RoleHost   Role = "host"
	RolePlayer Role = "player"
)

// Signer creates and verifies HMAC-SHA256 signed session tokens for hosts and players.
type Signer struct {
	secret []byte
}

// NewSigner initializes a Signer from secret, or generates an ephemeral 32-byte key if empty.
func NewSigner(secret string) (*Signer, error) {
	if secret != "" {
		return &Signer{secret: []byte(secret)}, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("generate session secret: %w", err)
	}
	return &Signer{secret: buf}, nil
}

// SignHost generates a host session token scoped to roomCode.
func (s *Signer) SignHost(roomCode string) string {
	payload := "h|" + strings.ToUpper(strings.TrimSpace(roomCode))
	return payload + "|" + s.macHex(payload)
}

// SignPlayer generates a player session token scoped to roomCode and playerID.
func (s *Signer) SignPlayer(roomCode, playerID string) string {
	payload := "p|" + strings.ToUpper(strings.TrimSpace(roomCode)) + "|" + playerID
	return payload + "|" + s.macHex(payload)
}

// Verify validates a token against expectedRoom and returns its role and playerID (empty for host).
func (s *Signer) Verify(token, expectedRoom string) (Role, string, bool) {
	token = strings.TrimSpace(token)
	expectedRoom = strings.ToUpper(strings.TrimSpace(expectedRoom))
	if token == "" || expectedRoom == "" {
		return "", "", false
	}

	parts := strings.Split(token, "|")
	switch parts[0] {
	case "h":
		if len(parts) != 3 || parts[1] != expectedRoom {
			return "", "", false
		}
		payload := "h|" + parts[1]
		if !s.verifyMAC(payload, parts[2]) {
			return "", "", false
		}
		return RoleHost, "", true

	case "p":
		if len(parts) != 4 || parts[1] != expectedRoom || parts[2] == "" {
			return "", "", false
		}
		payload := "p|" + parts[1] + "|" + parts[2]
		if !s.verifyMAC(payload, parts[3]) {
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

// IsHTTPS detects HTTPS directly or via reverse-proxy headers.
func IsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.Index(proto, ","); idx != -1 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

// KeyMaterial returns a 32-byte key derived from the signer secret for symmetric cookie encryption.
func (s *Signer) KeyMaterial() []byte {
	sum := sha256.Sum256(s.secret)
	return sum[:]
}

func (s *Signer) macHex(payload string) string {
	mac := hmac.New(sha256.New, s.secret)
	_, _ = mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Signer) verifyMAC(payload, sigHex string) bool {
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	expected := hmac.New(sha256.New, s.secret)
	_, _ = expected.Write([]byte(payload))
	return hmac.Equal(got, expected.Sum(nil))
}
