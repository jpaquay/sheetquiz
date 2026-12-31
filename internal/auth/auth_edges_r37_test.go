package auth

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR37SubkeyDerivationAndSignerRace(t *testing.T) {
	master := []byte(strings.Repeat("AuthMasterSecretR37", 3))
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			label := strings.Repeat("label", idx%4+1) + string(rune('A'+idx%26))
			sub := DeriveSubkey(master, label)
			if len(sub) != 32 {
				t.Errorf("expected 32-byte subkey, got %d", len(sub))
			}
			signer, err := NewSigner(string(sub))
			if err != nil {
				t.Errorf("NewSigner failed: %v", err)
				return
			}
			room := strings.Repeat("room", 3) + string(rune('0'+idx%10))
			user := strings.Repeat("user", 2) + string(rune('a'+idx%26))
			tok := signer.SignPlayerWithTTL(room, user, time.Minute*15)
			if tok == "" {
				t.Error("expected non-empty token")
			}
			role, parsedUser, ok := signer.Verify(tok, room)
			if !ok || role != RolePlayer || parsedUser != user {
				t.Errorf("Verify failed: ok=%v role=%v user=%v", ok, role, parsedUser)
			}
		}(i)
	}
	wg.Wait()
}
