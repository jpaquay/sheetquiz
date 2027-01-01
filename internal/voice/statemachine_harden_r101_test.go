package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type r101UnwrapErr struct {
	err error
	msg string
}

func (e *r101UnwrapErr) Error() string { return e.msg }
func (e *r101UnwrapErr) Unwrap() error { return e.err }

func TestStatemachineHardenR101ReconnectBackoffAndCancelTeardown(t *testing.T) {
	bridge := &upstreamBridge{
		cfg: Config{
			ReconnectBaseBackoff: 50 * time.Millisecond,
			ReconnectMaxBackoff:  1 * time.Second,
		},
	}

	d0 := bridge.reconnectBackoff(0)
	d1 := bridge.reconnectBackoff(1)
	d2 := bridge.reconnectBackoff(2)
	d10 := bridge.reconnectBackoff(10)

	if d0 <= 0 || d1 <= d0 || d2 <= d1 || d10 > 1*time.Second {
		t.Fatalf("unexpected backoff curve: d0=%v, d1=%v, d2=%v, d10=%v", d0, d1, d2, d10)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := defaultSleep(ctx, 100*time.Millisecond)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled during backoff sleep, got %v", err)
	}
}

func TestStatemachineHardenR101GeminiErrorAndTransitionsConcurrency(t *testing.T) {
	apiErr := &geminiAPIError{msg: "gemini-r101-fatal"}
	var wrapped error = apiErr
	for i := 0; i < 20; i++ {
		wrapped = &r101UnwrapErr{err: wrapped, msg: "wrap"}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to be true through multi-level wrap")
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = isValidState(StateSpeaking)
				_ = isValidTransition(StateSpeaking, StateReconnecting)
				_ = isValidTransition(StateReconnecting, StateResuming)
				_ = isNonRetryableGeminiError(apiErr)
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
				_ = defaultSleep(ctx, 5*time.Millisecond)
				cancel()
			}
		}(i)
	}
	wg.Wait()
}
