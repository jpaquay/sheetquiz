package auth

import (
	"testing"
	"time"
)

func TestSessionHardenR103Edges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()
	s, err := NewSigner("master-secret-r103-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	s.now = func() time.Time { return base }

	t.Run("derive_subkey_uniqueness", func(t *testing.T) {
		k1 := DeriveSubkey(s.KeyMaterial(), "label1")
		k2 := DeriveSubkey(s.KeyMaterial(), "label2")
		if string(k1) == string(k2) {
			t.Error("expected distinct subkeys for different labels")
		}
		if len(k1) == 0 || len(k2) == 0 {
			t.Error("expected non-empty subkeys")
		}
	})

	t.Run("ascii_case_helpers_and_digits", func(t *testing.T) {
		if asciiToUpper("abcXYZ") != "ABCXYZ" {
			t.Errorf("asciiToUpper = %q", asciiToUpper("abcXYZ"))
		}
		if asciiToLower("ABCxyz") != "abcxyz" {
			t.Errorf("asciiToLower = %q", asciiToLower("ABCxyz"))
		}
		if !isASCIIDigits("1234567890") {
			t.Error("expected ascii digits")
		}
		if isASCIIDigits("1234a56") {
			t.Error("expected non-digits to fail")
		}
	})

	t.Run("decode_strict_json_object", func(t *testing.T) {
		data := []byte(`{"a":1,"b":"hello"}`)
		var dst map[string]any
		err := decodeStrictJSONObject(data, nil, &dst)
		if err != nil {
			t.Fatalf("decodeStrictJSONObject: %v", err)
		}
	})

	t.Run("signer_ttl_and_verify_at", func(t *testing.T) {
		tok := s.SignPlayerWithTTL("ROOM103", "player-r103", 30*time.Minute)
		role, pid, ok := s.VerifyAt(tok, "ROOM103", base.Add(10*time.Minute))
		if !ok || role != RolePlayer || pid != "player-r103" {
			t.Fatalf("VerifyAt within TTL failed: ok=%v role=%v pid=%v", ok, role, pid)
		}

		// After TTL expires
		if _, _, ok := s.VerifyAt(tok, "ROOM103", base.Add(40*time.Minute)); ok {
			t.Error("expected VerifyAt to reject expired token after TTL")
		}
	})
}
