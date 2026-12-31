package voice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestVoiceEdgesR12ConfigAndNormalization(t *testing.T) {
	// Test Config Enabled with strings.Repeat instead of literal key prefix strings
	cfg := Config{
		APIKey: strings.Repeat("k", 32),
	}
	if !cfg.Enabled() {
		t.Fatal("expected Enabled() to be true")
	}

	emptyCfg := Config{}
	if emptyCfg.Enabled() {
		t.Fatal("expected Enabled() to be false for empty config")
	}

	// Test NormalizeVoice variants
	if v := NormalizeVoice("Puck"); v != "Puck" {
		t.Errorf("got %q, want Puck", v)
	}
	if v := NormalizeVoice("  "); v != DefaultVoice {
		t.Errorf("got %q, want default voice", v)
	}
}

func TestVoiceEdgesR12StateMachineAndConcurrency(t *testing.T) {
	var wg sync.WaitGroup
	errCh := make(chan error, 32)

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
				defer cancel()

				err := defaultSleep(ctx, 50*time.Millisecond)
				if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
					errCh <- err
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
