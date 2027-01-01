package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"testing"
)

func TestSignerMACNilAndEmptyKeyGuardsR53(t *testing.T) {
	payload := "h|ROOM1|1999999999"
	emptyKeyMAC := hmac.New(sha256.New, nil)
	_, _ = emptyKeyMAC.Write([]byte(payload))
	emptyKeySig := hex.EncodeToString(emptyKeyMAC.Sum(nil))

	var nilSigner *Signer
	if got := nilSigner.macHex(payload); got != "" {
		t.Fatalf("nilSigner.macHex = %q, want empty string", got)
	}
	if nilSigner.verifyMAC(payload, emptyKeySig) {
		t.Fatal("nilSigner.verifyMAC must fail closed")
	}

	zeroSigner := &Signer{}
	if got := zeroSigner.macHex(payload); got != "" {
		t.Fatalf("zeroSigner.macHex = %q, want empty string", got)
	}
	if zeroSigner.verifyMAC(payload, emptyKeySig) {
		t.Fatal("zeroSigner.verifyMAC must reject MAC computed with empty key")
	}

	signer, err := NewSigner("r53-test-signer-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	sig := signer.macHex(payload)
	if !signer.verifyMAC(payload, sig) {
		t.Fatal("valid signer failed to verify its own MAC")
	}
	if signer.verifyMAC(payload+"x", sig) {
		t.Fatal("valid signer accepted tampered payload")
	}
}

func TestSignerMACConcurrentRaceR53(t *testing.T) {
	signer, err := NewSigner("r53-race-signer-material")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	var nilSigner *Signer
	zeroSigner := &Signer{}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				payload := "h|R53|" + "2000000000"
				sig := signer.macHex(payload)
				if !signer.verifyMAC(payload, sig) {
					t.Errorf("concurrent verifyMAC failed")
				}
				if nilSigner.macHex(payload) != "" || nilSigner.verifyMAC(payload, sig) {
					t.Errorf("nilSigner did not fail closed")
				}
				if zeroSigner.macHex(payload) != "" || zeroSigner.verifyMAC(payload, sig) {
					t.Errorf("zeroSigner did not fail closed")
				}
			}
		}()
	}
	wg.Wait()
}
