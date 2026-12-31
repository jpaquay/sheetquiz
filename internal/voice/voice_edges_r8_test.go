package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestVoiceEdgesR8CanceledContextPrecedenceAndSelect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel

	// Check ctx.Err() first when testing canceled ctx precedence in select/operations.
	if err := ctx.Err(); err == nil {
		t.Fatal("expected context to be canceled")
	}

	err := defaultSleep(ctx, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from defaultSleep with canceled ctx, got %v", err)
	}
}

func TestVoiceEdgesR8ConcurrentBridgeMetricsAndTransitionsRace(t *testing.T) {
	metrics := BridgeMetrics{
		State: StateIdle,
		Epoch: 1,
	}
	var mu sync.Mutex

	var wg sync.WaitGroup
	const workers = 10
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				mu.Lock()
				metrics.TransitionCount++
				metrics.DroppedAudioFrames++
				if j%2 == 0 {
					metrics.State = StateSpeaking
				} else {
					metrics.State = StateInterrupted
				}
				_ = metrics.State
				mu.Unlock()
			}
		}(i)
	}

	wg.Wait()
	if metrics.TransitionCount != workers*100 {
		t.Errorf("expected transition count %d, got %d", workers*100, metrics.TransitionCount)
	}
}
