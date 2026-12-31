package auth

import (
	"strings"
	"testing"
)

func TestAuthEdgesR13SessionAndMAC(t *testing.T) {
	// Test isASCIIDigits edge cases
	if isASCIIDigits("") {
		t.Error("expected false for empty string")
	}
	if !isASCIIDigits("1234567890") {
		t.Error("expected true for ASCII digits")
	}
	if isASCIIDigits("123a5") {
		t.Error("expected false for non-digit string")
	}

	// Test nil signer key material
	var nilSigner *Signer
	if nilSigner.KeyMaterial() != nil {
		t.Error("expected nil key material for nil signer")
	}

	// Empty secret generates an ephemeral key
	emptySigner, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	if emptySigner.KeyMaterial() == nil {
		t.Error("expected non-nil ephemeral key material for empty secret signer")
	}

	// Test verifyMAC edge cases
	signer, err := NewSigner(strings.Repeat("k", 32))
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	payload := "test-session-payload"
	validMAC := signer.macHex(payload)

	// Short signature
	if signer.verifyMAC(payload, validMAC[:10]) {
		t.Error("expected verifyMAC to fail for short signature")
	}

	// Uppercase signature (fails isLowerHex)
	if signer.verifyMAC(payload, strings.ToUpper(validMAC)) {
		t.Error("expected verifyMAC to fail for uppercase signature")
	}

	// Invalid hex characters
	if signer.verifyMAC(payload, strings.Repeat("z", 64)) {
		t.Error("expected verifyMAC to fail for non-hex signature")
	}

	// hasInvalidTokenChars
	if !hasInvalidTokenChars("player|id") {
		t.Error("expected true for pipe character in token")
	}
	if hasInvalidTokenChars("playerid123") {
		t.Error("expected false for valid token chars")
	}
}
