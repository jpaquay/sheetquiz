package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type r93UnwrapErr struct {
	err error
	msg string
}

func (e *r93UnwrapErr) Error() string { return e.msg }
func (e *r93UnwrapErr) Unwrap() error { return e.err }

func TestStatemachineHardenR93SleepAndCancellation(t *testing.T) {
	if err := defaultSleep(context.Background(), 0); err != nil {
		t.Fatalf("unexpected error for zero sleep: %v", err)
	}
	if err := defaultSleep(context.Background(), -time.Second); err != nil {
		t.Fatalf("unexpected error for negative sleep: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultSleep(ctx, 10*time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	if err := defaultSleep(nil, 5*time.Millisecond); err != nil {
		t.Fatalf("expected nil error with nil context, got %v", err)
	}
}

func TestStatemachineHardenR93ErrorUnwrapEdges(t *testing.T) {
	if isNonRetryableGeminiError(nil) {
		t.Fatal("nil error should be retryable (false)")
	}

	apiErr := &geminiAPIError{msg: "gemini r93 fatal"}
	var wrapped error = apiErr
	for i := 0; i < 10; i++ {
		wrapped = &r93UnwrapErr{err: wrapped, msg: "level"}
	}

	if !isNonRetryableGeminiError(wrapped) {
		t.Fatal("expected isNonRetryableGeminiError to find geminiAPIError through wrapping")
	}

	var deep error = apiErr
	for i := 0; i < 100; i++ {
		deep = &r93UnwrapErr{err: deep, msg: "deep"}
	}
	if isNonRetryableGeminiError(deep) {
		t.Fatal("expected max depth exceeded to return false")
	}
}

func TestStatemachineHardenR93ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
				_ = defaultSleep(ctx, 2*time.Millisecond)
				cancel()

				_ = isNonRetryableGeminiError(&geminiAPIError{msg: "test-err"})
				_ = isValidState(StateSpeaking)
				_ = isValidTransition(StateSpeaking, StateIdle)
			}
		}(i)
	}
	wg.Wait()
}
