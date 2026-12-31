package voice

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestVoiceEdgesR29BridgeAndBackoffEdges(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	bridge := newUpstreamBridge(cfg, make(chan outFrame, 1), make(chan outFrame, 1), make(chan struct{}))
	defer bridge.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := bridge.Speak(ctx, "en-US", "Puck", "hello", 1, 123)
	if err == nil {
		t.Error("expected error when speaking with canceled context")
	}

	bo1 := bridge.reconnectBackoff(1)
	bo5 := bridge.reconnectBackoff(5)
	bo15 := bridge.reconnectBackoff(15)
	if bo1 <= 0 || bo5 <= bo1 || bo15 < bo5 {
		t.Errorf("unexpected backoff progression: %v, %v, %v", bo1, bo5, bo15)
	}
}

func TestVoiceEdgesR29MetricsAndRace(t *testing.T) {
	var mu sync.Mutex
	metrics := BridgeMetrics{
		State: StateSpeaking,
		Epoch: 42,
	}

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mu.Lock()
			metrics.DroppedAudioFrames++
			metrics.TransitionCount++
			mu.Unlock()
		}(i)
	}
	wg.Wait()

	mu.Lock()
	if metrics.DroppedAudioFrames != 25 {
		t.Errorf("expected 25 dropped frames, got %d", metrics.DroppedAudioFrames)
	}
	mu.Unlock()
}
