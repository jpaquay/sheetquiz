package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

type r70CyclicError struct {
	next error
}

func (e *r70CyclicError) Error() string { return "cyclic-r70" }
func (e *r70CyclicError) Unwrap() error { return e.next }

type r70CustomAsError struct {
	target *geminiAPIError
}

func (e *r70CustomAsError) Error() string { return "custom-as-r70" }
func (e *r70CustomAsError) As(dst any) bool {
	if p, ok := dst.(**geminiAPIError); ok {
		*p = e.target
		return true
	}
	return false
}

func TestVoiceHardenR70NonRetryableGeminiErrorEdges(t *testing.T) {
	var nilAPI *geminiAPIError
	realAPI := &geminiAPIError{msg: "quota exceeded"}

	cyclic := &r70CyclicError{}
	cyclic.next = cyclic

	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"generic", errors.New("transient"), false},
		{"typed_nil", nilAPI, false},
		{"wrapped_typed_nil", fmt.Errorf("wrap: %w", nilAPI), false},
		{"real", realAPI, true},
		{"wrapped_real", fmt.Errorf("wrap: %w", realAPI), true},
		{"join_typed_nil_then_real", errors.Join(nilAPI, realAPI), true},
		{"join_real_then_typed_nil", errors.Join(realAPI, nilAPI), true},
		{"wrapped_join_typed_nil_then_real", fmt.Errorf("outer: %w", errors.Join(nilAPI, realAPI)), true},
		{"join_only_typed_nil", errors.Join(nilAPI, errors.New("other")), false},
		{"nested_multi_join", errors.Join(fmt.Errorf("a: %w", nilAPI), errors.Join(errors.New("b"), realAPI)), true},
		{"custom_as_real", &r70CustomAsError{target: realAPI}, true},
		{"custom_as_nil", &r70CustomAsError{target: nilAPI}, false},
		{"cyclic_unwrap_terminates", cyclic, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isNonRetryableGeminiError(tc.err); got != tc.want {
				t.Fatalf("isNonRetryableGeminiError(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestVoiceHardenR70StateTransitionMatrixAndRace(t *testing.T) {
	allStates := []BridgeState{
		StateIdle,
		StateSpeaking,
		StateInterrupted,
		StateResuming,
		StateReconnecting,
		StateError,
		StateClosed,
	}
	invalidStates := []BridgeState{
		"",
		"IDLE",
		"idle ",
		"idle\x00",
		"idle\u202e",
		"unknown-r70",
	}

	for _, bad := range invalidStates {
		if isValidState(bad) {
			t.Errorf("isValidState(%q) = true, want false", bad)
		}
		for _, s := range allStates {
			if isValidTransition(bad, s) || isValidTransition(s, bad) {
				t.Errorf("transition involving invalid state %q/%q allowed", bad, s)
			}
		}
	}

	for _, to := range allStates {
		if isValidTransition(StateClosed, to) {
			t.Errorf("StateClosed -> %q must be rejected", to)
		}
	}

	var wg sync.WaitGroup
	var nilAPI *geminiAPIError
	realAPI := &geminiAPIError{msg: "bad request"}
	joined := errors.Join(nilAPI, realAPI)

	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				s := allStates[i%len(allStates)]
				_ = isValidState(s)
				_ = isValidTransition(s, allStates[(i+1)%len(allStates)])
				if !isNonRetryableGeminiError(joined) {
					t.Errorf("joined typed-nil+real error returned retryable")
				}
				if isNonRetryableGeminiError(nilAPI) {
					t.Errorf("typed-nil returned non-retryable")
				}
				if err := defaultSleep(context.Background(), time.Microsecond); err != nil {
					t.Errorf("defaultSleep failed: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
