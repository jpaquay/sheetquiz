package voice

import (
	"context"
	"time"
)

// BridgeState represents the deterministic lifecycle state of an upstream voice bridge.
type BridgeState string

const (
	StateIdle         BridgeState = "idle"
	StateSpeaking     BridgeState = "speaking"
	StateInterrupted  BridgeState = "interrupted"
	StateResuming     BridgeState = "resuming"
	StateReconnecting BridgeState = "reconnecting"
	StateError        BridgeState = "error"
	StateClosed       BridgeState = "closed"
)

const (
	DefaultMaxReconnectAttempts = 3
	MaxAllowedReconnectAttempts = 10
	DefaultReconnectBaseBackoff = 150 * time.Millisecond
	DefaultReconnectMaxBackoff  = 2 * time.Second
	DefaultInterruptFlushSLA    = 150 * time.Millisecond
)

// validStateTransitions defines allowed outbound transitions for each non-terminal state.
// Self-transitions are treated as idempotent no-ops. StateClosed is strictly terminal.
var validStateTransitions = map[BridgeState]map[BridgeState]bool{
	StateIdle: {
		StateSpeaking:     true,
		StateInterrupted:  true,
		StateReconnecting: true,
		StateResuming:     true,
		StateError:        true,
		StateClosed:       true,
	},
	StateSpeaking: {
		StateIdle:         true,
		StateInterrupted:  true,
		StateReconnecting: true,
		StateResuming:     true,
		StateError:        true,
		StateClosed:       true,
	},
	StateInterrupted: {
		StateIdle:         true,
		StateResuming:     true,
		StateReconnecting: true,
		StateSpeaking:     true,
		StateError:        true,
		StateClosed:       true,
	},
	StateReconnecting: {
		StateResuming:    true,
		StateSpeaking:    true,
		StateInterrupted: true,
		StateIdle:        true,
		StateError:       true,
		StateClosed:      true,
	},
	StateResuming: {
		StateSpeaking:     true,
		StateReconnecting: true,
		StateInterrupted:  true,
		StateIdle:         true,
		StateError:        true,
		StateClosed:       true,
	},
	StateError: {
		StateIdle:         true,
		StateReconnecting: true,
		StateResuming:     true,
		StateSpeaking:     true,
		StateClosed:       true,
	},
	StateClosed: {},
}

// BridgeMetrics is a read-only snapshot of bridge state and deterministic counters.
type BridgeMetrics struct {
	State                BridgeState   `json:"state"`
	Epoch                uint64        `json:"epoch"`
	DroppedAudioFrames   uint64        `json:"dropped_audio_frames"`
	EvictedAudioFrames   uint64        `json:"evicted_audio_frames"`
	DrainedAudioFrames   uint64        `json:"drained_audio_frames"`
	StaleFramesDropped   uint64        `json:"stale_frames_dropped"`
	OversizedAudioFrames uint64        `json:"oversized_audio_frames"`
	MalformedAudioFrames uint64        `json:"malformed_audio_frames"`
	MalformedJSONFrames  uint64        `json:"malformed_json_frames"`
	InterruptCount       uint64        `json:"interrupt_count"`
	ReconnectAttempts    uint64        `json:"reconnect_attempts"`
	ReconnectSuccesses   uint64        `json:"reconnect_successes"`
	ReconnectFailures    uint64        `json:"reconnect_failures"`
	TransitionCount      uint64        `json:"transition_count"`
	InvalidTransitions   uint64        `json:"invalid_transitions"`
	LastInterruptFlush   time.Duration `json:"last_interrupt_flush"`
	LastError            string        `json:"last_error,omitempty"`
	Closed               bool          `json:"closed"`
}

// StateTransition records a single state change for deterministic test inspection.
type StateTransition struct {
	From BridgeState
	To   BridgeState
	At   time.Time
}

type geminiAPIError struct {
	msg string
}

func (e *geminiAPIError) Error() string {
	if e == nil {
		return ""
	}
	return e.msg
}

const maxErrorUnwrapDepth = 64

func isNonRetryableGeminiError(err error) bool {
	return hasNonNilGeminiAPIError(err, 0)
}

func hasNonNilGeminiAPIError(err error, depth int) bool {
	if err == nil || depth > maxErrorUnwrapDepth {
		return false
	}
	if apiErr, ok := err.(*geminiAPIError); ok && apiErr != nil {
		return true
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		if hasNonNilGeminiAPIError(u.Unwrap(), depth+1) {
			return true
		}
	} else if u, ok := err.(interface{ Unwrap() []error }); ok {
		for _, sub := range u.Unwrap() {
			if hasNonNilGeminiAPIError(sub, depth+1) {
				return true
			}
		}
	}
	if a, ok := err.(interface{ As(any) bool }); ok {
		var apiErr *geminiAPIError
		if a.As(&apiErr) && apiErr != nil {
			return true
		}
	}
	return false
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	if ctx == nil {
		<-t.C
		return nil
	}
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func isValidState(s BridgeState) bool {
	_, ok := validStateTransitions[s]
	return ok
}

func isValidTransition(from, to BridgeState) bool {
	if from == StateClosed {
		return false
	}
	allowed, ok := validStateTransitions[from]
	if !ok || !isValidState(to) {
		return false
	}
	if from == to {
		return true
	}
	return allowed[to]
}
