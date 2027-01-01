package voice

import (
	"context"
	"testing"
	"time"
)

func TestStatemachineHardenR163TransitionAndSleepEdges(t *testing.T) {
	if isValidTransition(StateIdle, StateSpeaking) != true {
		t.Error("expected Idle -> Speaking transition to be valid")
	}
	if isValidTransition(StateError, StateIdle) != true {
		t.Error("expected Error -> Idle transition to be valid")
	}
	if isValidTransition(StateClosed, StateSpeaking) != false {
		t.Error("expected Closed -> Speaking transition to be invalid")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-canceled

	err := defaultSleep(ctx, 50*time.Millisecond)
	if err == nil {
		t.Error("expected context cancellation error from defaultSleep")
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel2()

	err2 := defaultSleep(ctx2, 1*time.Millisecond)
	if err2 != nil {
		t.Errorf("unexpected error from defaultSleep: %v", err2)
	}
}
