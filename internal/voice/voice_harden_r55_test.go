package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestVoiceStateMachineHardenR55EdgesAndRace(t *testing.T) {
	t.Run("gemini_api_error_and_non_retryable", func(t *testing.T) {
		var nilErr *geminiAPIError
		if got := nilErr.Error(); got != "" {
			t.Errorf("nilErr.Error() = %q, want empty string", got)
		}
		if isNonRetryableGeminiError(nil) {
			t.Error("isNonRetryableGeminiError(nil) should be false")
		}
		if isNonRetryableGeminiError(errors.New("generic error")) {
			t.Error("generic error should not be non-retryable gemini error")
		}
		apiErr := &geminiAPIError{msg: "api quota exceeded"}
		if got := apiErr.Error(); got != "api quota exceeded" {
			t.Errorf("apiErr.Error() = %q", got)
		}
		if !isNonRetryableGeminiError(apiErr) {
			t.Error("apiErr should be non-retryable gemini error")
		}
	})

	t.Run("default_sleep_edges", func(t *testing.T) {
		// Zero or negative duration
		if err := defaultSleep(context.Background(), 0); err != nil {
			t.Errorf("defaultSleep(0) error: %v", err)
		}
		if err := defaultSleep(context.Background(), -time.Millisecond); err != nil {
			t.Errorf("defaultSleep(-1ms) error: %v", err)
		}

		// Nil context
		if err := defaultSleep(nil, 5*time.Millisecond); err != nil {
			t.Errorf("defaultSleep(nil context) error: %v", err)
		}

		// Cancelled context
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := defaultSleep(ctx, 50*time.Millisecond); !errors.Is(err, context.Canceled) {
			t.Errorf("defaultSleep with cancelled context error = %v, want context.Canceled", err)
		}
	})

	t.Run("state_machine_validations_and_transitions", func(t *testing.T) {
		if !isValidState(StateIdle) || !isValidState(StateSpeaking) || !isValidState(StateClosed) {
			t.Error("expected valid states to return true")
		}
		if isValidState(BridgeState("invalid_state_r55")) {
			t.Error("invalid state should return false")
		}

		// Terminal Closed state
		if isValidTransition(StateClosed, StateIdle) {
			t.Error("transitions from StateClosed should be forbidden")
		}

		// Self transitions
		if !isValidTransition(StateIdle, StateIdle) {
			t.Error("self-transition for StateIdle should be allowed")
		}

		// Valid transition
		if !isValidTransition(StateIdle, StateSpeaking) {
			t.Error("transition from StateIdle to StateSpeaking should be allowed")
		}

		// Invalid transition/state combination
		if isValidTransition(StateIdle, BridgeState("nonexistent")) {
			t.Error("transition to nonexistent state should be false")
		}
	})

	t.Run("concurrent_state_machine_validations_race", func(t *testing.T) {
		states := []BridgeState{
			StateIdle, StateSpeaking, StateInterrupted,
			StateResuming, StateReconnecting, StateError, StateClosed,
		}
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 200; j++ {
					s := states[j%len(states)]
					target := states[(j+1)%len(states)]
					_ = isValidState(s)
					_ = isValidTransition(s, target)
					_ = isNonRetryableGeminiError(&geminiAPIError{msg: "race"})
					_ = defaultSleep(context.Background(), time.Microsecond)
				}
			}()
		}
		wg.Wait()
	})
}
