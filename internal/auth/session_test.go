package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSignerHostAndPlayer(t *testing.T) {
	s, err := NewSigner("test-secret-key")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	hostTok := s.SignHost("k7p9m2")
	role, pid, ok := s.Verify(hostTok, "K7P9M2")
	if !ok || role != RoleHost || pid != "" {
		t.Fatalf("unexpected host verify: role=%q pid=%q ok=%v", role, pid, ok)
	}

	if _, _, ok := s.Verify(hostTok, "OTHER1"); ok {
		t.Fatal("expected host token for wrong room to fail")
	}

	playerTok := s.SignPlayer("K7P9M2", "player-abc")
	role, pid, ok = s.Verify(playerTok, "K7P9M2")
	if !ok || role != RolePlayer || pid != "player-abc" {
		t.Fatalf("unexpected player verify: role=%q pid=%q ok=%v", role, pid, ok)
	}

	// Tamper signature deterministically at len(playerTok)-2
	targetIdx := len(playerTok) - 2
	char := playerTok[targetIdx]
	replacement := "A"
	if char == 'A' {
		replacement = "0"
	}
	tampered := playerTok[:targetIdx] + replacement + playerTok[targetIdx+1:]
	if _, _, ok := s.Verify(tampered, "K7P9M2"); ok {
		t.Fatal("expected tampered token to fail")
	}
}

func TestSignerExpirationClaim(t *testing.T) {
	base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s, err := NewSigner("exp-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	hostTok := s.SignHostWithTTL("ROOM1", 10*time.Minute)
	playerTok := s.SignPlayerWithTTL("ROOM1", "p1", 10*time.Minute)

	// Valid just before expiry.
	if role, _, ok := s.VerifyAt(hostTok, "ROOM1", base.Add(9*time.Minute+59*time.Second)); !ok || role != RoleHost {
		t.Fatalf("expected host token valid before expiry, got ok=%v role=%q", ok, role)
	}
	if role, pid, ok := s.VerifyAt(playerTok, "ROOM1", base.Add(9*time.Minute+59*time.Second)); !ok || role != RolePlayer || pid != "p1" {
		t.Fatalf("expected player token valid before expiry, got ok=%v role=%q pid=%q", ok, role, pid)
	}

	// Expired at exact exp timestamp and after.
	if _, _, ok := s.VerifyAt(hostTok, "ROOM1", base.Add(10*time.Minute)); ok {
		t.Fatal("expected host token at exact exp to be rejected")
	}
	if _, _, ok := s.VerifyAt(playerTok, "ROOM1", base.Add(11*time.Minute)); ok {
		t.Fatal("expected expired player token to be rejected")
	}

	// Tampering exp field must fail MAC verification.
	parts := strings.Split(hostTok, "|")
	parts[2] = "9999999999"
	if _, _, ok := s.VerifyAt(strings.Join(parts, "|"), "ROOM1", base); ok {
		t.Fatal("expected tampered exp host token to fail")
	}

	// Legacy token without exp must be rejected.
	legacyPayload := "h|ROOM1"
	legacyTok := legacyPayload + "|" + s.macHex(legacyPayload)
	if _, _, ok := s.VerifyAt(legacyTok, "ROOM1", base); ok {
		t.Fatal("expected legacy token without exp to be rejected")
	}
}

func TestDomainSeparatedSubkeys(t *testing.T) {
	master := []byte("shared-master-secret")
	sessionKey := DeriveSubkey(master, subkeyLabelSessionHMAC)
	proxyKey := DeriveSubkey(master, subkeyLabelProxyHMAC)
	oauthKey := DeriveSubkey(master, subkeyLabelOAuthAESGCM)
	keyMat := DeriveSubkey(master, subkeyLabelKeyMaterial)

	keys := map[string][]byte{
		"session":     sessionKey,
		"proxy":       proxyKey,
		"oauth":       oauthKey,
		"keymaterial": keyMat,
	}
	for name, k := range keys {
		if len(k) != 32 {
			t.Fatalf("%s subkey length = %d, want 32", name, len(k))
		}
	}
	for n1, k1 := range keys {
		for n2, k2 := range keys {
			if n1 != n2 && bytes.Equal(k1, k2) {
				t.Fatalf("subkeys %s and %s must be distinct", n1, n2)
			}
		}
	}

	// Verify Signer uses the derived session subkey, not the raw secret.
	s, err := NewSigner(string(master))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	payload := "h|ROOM1|9999999999"
	rawMAC := hmac.New(sha256.New, master)
	_, _ = rawMAC.Write([]byte(payload))
	forged := payload + "|" + hex.EncodeToString(rawMAC.Sum(nil))
	if _, _, ok := s.Verify(forged, "ROOM1"); ok {
		t.Fatal("token signed with raw secret instead of domain-separated subkey must fail")
	}
}

func TestSignerRejectsPipeInPlayerID(t *testing.T) {
	s, err := NewSigner("pipe-test-secret")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if tok := s.SignHost("BAD|ROOM"); tok != "" {
		t.Fatalf("expected SignHost to reject pipe in roomCode, got %q", tok)
	}
	if tok := s.SignHost("   "); tok != "" {
		t.Fatalf("expected SignHost to reject empty roomCode, got %q", tok)
	}
	if tok := s.SignPlayer("BAD|ROOM", "p1"); tok != "" {
		t.Fatalf("expected SignPlayer to reject pipe in roomCode, got %q", tok)
	}
	if tok := s.SignPlayer("ROOM1", "bad|id"); tok != "" {
		t.Fatalf("expected SignPlayer to reject pipe in playerID, got %q", tok)
	}
	payload := "p|ROOM1|bad|id|9999999999"
	tok := payload + "|" + s.macHex(payload)
	if _, _, ok := s.Verify(tok, "ROOM1"); ok {
		t.Fatal("expected Verify to reject malformed pipe-delimited token")
	}
	if s.verifyMAC("h|ROOM1|9999999999", "deadbeef") {
		t.Fatal("expected verifyMAC to reject short hex MAC")
	}
}

func TestIsHTTPSTrustedProxyBoundary(t *testing.T) {
	// Trusted proxy RemoteAddrs (loopback, RFC1918, CGNAT/Cloud Run Envoy, link-local) honor X-Forwarded-Proto.
	for _, remote := range []string{"127.0.0.1:8080", "[::1]:443", "10.0.0.5:1234", "172.16.0.9:4321", "192.168.1.10:80", "100.64.1.2:8080", "169.254.1.1:80"} {
		req := httptest.NewRequest(http.MethodGet, "http://quiz.netdev.be/", nil)
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-Proto", "https")
		if !IsTrustedProxyAddr(remote) {
			t.Fatalf("expected IsTrustedProxyAddr(%q) = true", remote)
		}
		if !IsHTTPS(req) {
			t.Fatalf("expected IsHTTPS=true for trusted proxy %q", remote)
		}
	}

	// Untrusted public RemoteAddr cannot spoof X-Forwarded-Proto: https.
	for _, remote := range []string{"198.51.100.44:12345", "203.0.113.10:5000", "2606:4700:4700::1111:443"} {
		req := httptest.NewRequest(http.MethodGet, "http://quiz.netdev.be/", nil)
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-Proto", "https")
		if IsTrustedProxyAddr(remote) {
			t.Fatalf("expected IsTrustedProxyAddr(%q) = false", remote)
		}
		if IsHTTPS(req) {
			t.Fatalf("expected IsHTTPS=false for untrusted remote %q spoofing X-Forwarded-Proto", remote)
		}
	}
}
