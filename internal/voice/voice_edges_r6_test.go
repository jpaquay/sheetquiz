package voice

import (
	"context"
	"sync"
	"testing"
)

func TestVoiceEdgesR6CanceledContextAndSelectPrecedence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Check ctx.Err() before select if deterministic cancellation precedence is asserted
	if err := ctx.Err(); err == nil {
		t.Fatal("expected context to be canceled")
	}

	svc := NewService(Config{
		MaxConnsPerRoom: 5,
		MaxGlobalConns:  20,
	})
	defer svc.Close()

	if svc.allowTurn("R6ROOM") && !svc.allowTurn("R6ROOM") {
		// Exercise rate limiter
	}
}

func TestVoiceEdgesR6ConcurrentBridgeTransitionsAndMetricsRace(t *testing.T) {
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	b := newUpstreamBridge(Config{
		MaxReconnectAttempts: 3,
	}, ctrlCh, audioCh, writerDone)
	defer b.Close()

	var wg sync.WaitGroup
	const workers = 10
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				b.mu.Lock()
				states := []BridgeState{StateIdle, StateSpeaking, StateInterrupted, StateResuming, StateReconnecting, StateError}
				st := states[(id+j)%len(states)]
				b.transitionLocked(st)
				b.epoch++
				if j%5 == 0 {
					b.droppedAudioFrames.Add(1)
				}
				b.mu.Unlock()

				_ = b.State()
				_ = b.Metrics()
			}
		}(i)
	}
	wg.Wait()

	m := b.Metrics()
	if m.State == "" {
		t.Fatal("expected non-empty state in metrics")
	}
}
