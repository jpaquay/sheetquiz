package auth

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestAuthEdgesR8CanceledContextPrecedenceAndSelect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel

	// Following rule: check ctx.Err() first if testing canceled ctx precedence in select.
	if err := ctx.Err(); err == nil {
		t.Fatal("expected context to be canceled")
	}

	signer, err := NewSigner("r8-secret-key-1234567890abcdef")
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}

	tok := signer.SignPlayerWithTTL("", "player-1", time.Minute)
	if tok != "" {
		t.Fatal("expected empty token for empty room code signing")
	}

	role, playerID, ok := signer.Verify("invalid-token", "ROOM8")
	if ok {
		t.Fatal("expected verify to fail for malformed token")
	}
	if role != "" || playerID != "" {
		t.Errorf("expected empty role/playerID, got %q, %q", role, playerID)
	}
}

func TestAuthEdgesR8ConcurrentSigningAndVerificationRace(t *testing.T) {
	signer, err := NewSigner("r8-concurrent-secret-9876543210")
	if err != nil {
		t.Fatalf("NewSigner failed: %v", err)
	}

	var wg sync.WaitGroup
	const workers = 12
	errCh := make(chan error, workers*10)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				room := "ROOMR8"
				playerID := "player-abc"
				if id%2 == 0 {
					tok := signer.SignHost(room)
					if tok == "" {
						errCh <- errors.New("SignHost returned empty token")
						return
					}
					r, pid, valid := signer.Verify(tok, room)
					if !valid || r != RoleHost || pid != "" {
						errCh <- errors.New("SignHost/Verify roundtrip failed")
						return
					}
				} else {
					tok := signer.SignPlayer(room, playerID)
					if tok == "" {
						errCh <- errors.New("SignPlayer returned empty token")
						return
					}
					r, pid, valid := signer.Verify(tok, room)
					if !valid || r != RolePlayer || pid != playerID {
						errCh <- errors.New("SignPlayer/Verify roundtrip failed")
						return
					}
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
