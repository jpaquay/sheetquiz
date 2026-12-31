package auth

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR30SignerAndDeriveSubkeyRace(t *testing.T) {
	masterKey := []byte(strings.Repeat("M", 32))

	var wg sync.WaitGroup
	var mu sync.Mutex
	subkeys := make([][]byte, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			label := strings.Repeat("subkey", 2) + string(rune('a'+idx%5))
			sk := DeriveSubkey(masterKey, label)
			if len(sk) != 32 {
				t.Errorf("expected 32-byte subkey, got %d", len(sk))
			}
			mu.Lock()
			subkeys[idx] = sk
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	keyMat := strings.Repeat("k", 32)
	signer, err := NewSigner(keyMat)
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}

	room := strings.Repeat("R", 16)
	token := signer.SignHostWithTTL(room, time.Hour)
	if token == "" {
		t.Fatal("expected non-empty host token")
	}

	role, _, ok := signer.Verify(token, room)
	if !ok || role != RoleHost {
		t.Errorf("Verify failed: ok=%v role=%v", ok, role)
	}
}
