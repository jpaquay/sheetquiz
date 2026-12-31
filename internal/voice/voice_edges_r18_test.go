package voice

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestVoiceEdgesR18SpeakAndSleepRace(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	bridge := newUpstreamBridge(cfg, make(chan outFrame, 10), make(chan outFrame, 10), make(chan struct{}))
	defer bridge.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	err := bridge.Speak(ctx, "en-US", "Puck", "hello test message", 1, 456)
	_ = err

	sm := NewService(cfg)
	defer sm.Close()

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func(val int) {
			defer wg.Done()
			_ = cfg.Enabled()
			_ = NormalizeVoice("puck")
			_ = SystemInstruction("en")
		}(i)
	}
	wg.Wait()
}
