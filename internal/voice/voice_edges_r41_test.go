package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestVoiceEdgesR41StateMachineAndSleep(t *testing.T) {
	t.Run("default_sleep_edges", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := defaultSleep(ctx, 10*time.Millisecond); err == nil {
			t.Error("expected context cancelled error from defaultSleep")
		}

		if err := defaultSleep(context.Background(), -1*time.Second); err != nil {
			t.Errorf("expected nil for negative sleep, got %v", err)
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		go func() {
			time.Sleep(5 * time.Millisecond)
			cancel2()
		}()
		start := time.Now()
		err := defaultSleep(ctx2, 500*time.Millisecond)
		if err == nil {
			t.Error("expected error due to cancel during sleep")
		}
		if time.Since(start) > 200*time.Millisecond {
			t.Error("sleep did not cancel promptly")
		}
	})

	t.Run("gemini_error_helpers", func(t *testing.T) {
		var apiErr *geminiAPIError
		if isNonRetryableGeminiError(apiErr) {
			t.Error("nil apiErr should not be non-retryable")
		}
		apiErr = &geminiAPIError{msg: "quota exceeded"}
		if !isNonRetryableGeminiError(apiErr) {
			t.Error("geminiAPIError should be non-retryable")
		}
		if apiErr.Error() != "quota exceeded" {
			t.Errorf("unexpected error message: %q", apiErr.Error())
		}
		var nilAPI *geminiAPIError
		if nilAPI.Error() != "" {
			t.Errorf("nil error msg should be empty, got %q", nilAPI.Error())
		}
	})

	t.Run("concurrent_state_machine_race", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = isValidState(StateIdle)
				_ = isValidState(StateSpeaking)
				_ = isValidTransition(StateIdle, StateReconnecting)
				_ = isValidTransition(StateClosed, StateIdle)
			}()
		}
		wg.Wait()
	})
}
