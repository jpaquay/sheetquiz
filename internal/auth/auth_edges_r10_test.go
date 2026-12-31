package auth

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR10EphemeralSignerAndTTL(t *testing.T) {
	signer, err := NewSigner("")
	if err != nil {
		t.Fatalf("NewSigner ephemeral failed: %v", err)
	}

	room := "R10ROOM"
	playerID := "player-r10"

	tok := signer.SignPlayerWithTTL(room, playerID, time.Second)
	if tok == "" {
		t.Fatal("expected non-empty token")
	}

	role, pid, ok := signer.Verify(tok, room)
	if !ok || role != RolePlayer || pid != playerID {
		t.Fatalf("expected valid verification, got ok=%v, role=%v, pid=%v", ok, role, pid)
	}

	// Test invalid room code signing
	if s := signer.SignHost("  "); s != "" {
		t.Errorf("expected empty token for whitespace room, got %q", s)
	}
	if s := signer.SignHost("ROOM|INVALID"); s != "" {
		t.Errorf("expected empty token for invalid room code chars, got %q", s)
	}
}

func TestAuthEdgesR10ConcurrentSignVerifyStress(t *testing.T) {
	signer, err := NewSigner("r10-master-secret-key-material-999")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 16
	const iterations = 100
	errCh := make(chan error, workers*2)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := fmt.Sprintf("ROOM%d", id)
			for j := 0; j < iterations; j++ {
				pid := fmt.Sprintf("p-%d-%d", id, j)
				tok := signer.SignPlayer(room, pid)
				if tok == "" {
					errCh <- fmt.Errorf("SignPlayer returned empty token for worker %d iter %d", id, j)
					return
				}
				role, gotPID, ok := signer.Verify(tok, room)
				if !ok || role != RolePlayer || gotPID != pid {
					errCh <- fmt.Errorf("Verify failed for worker %d iter %d", id, j)
					return
				}

				hostTok := signer.SignHost(room)
				if hostTok == "" {
					errCh <- fmt.Errorf("SignHost returned empty token for worker %d", id)
					return
				}
				hRole, hPID, hOk := signer.Verify(hostTok, room)
				if !hOk || hRole != RoleHost || hPID != "" {
					errCh <- fmt.Errorf("Verify host failed for worker %d", id)
					return
				}
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
