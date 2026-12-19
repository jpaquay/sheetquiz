package auth

import "testing"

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

	// Tamper signature
	tampered := playerTok[:len(playerTok)-2] + "00"
	if _, _, ok := s.Verify(tampered, "K7P9M2"); ok {
		t.Fatal("expected tampered token to fail")
	}
}
