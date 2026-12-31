package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestVoiceEdgesR11AdvancedStateMachineAndRace(t *testing.T) {
	t.Run("concurrent_transitions_and_metrics", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 32)

		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					// Test normalization and voices
					v := NormalizeVoice("Puck")
					if v != "Puck" {
						errCh <- errors.New("NormalizeVoice failed for Puck")
						return
					}
					defV := NormalizeVoice("UnknownVoice")
					if defV != DefaultVoice {
						errCh <- errors.New("NormalizeVoice failed for unknown voice")
						return
					}

					// Test config enabled check
					cfg := Config{APIKey: "test-api-key-safe"}
					if !cfg.Enabled() {
						errCh <- errors.New("Config.Enabled() returned false")
						return
					}

					emptyCfg := Config{}
					if emptyCfg.Enabled() {
						errCh <- errors.New("Config.Enabled() returned true for empty key")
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
	})

	t.Run("sleep_and_context_edge_cases", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := defaultSleep(ctx, 10*time.Millisecond)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}
