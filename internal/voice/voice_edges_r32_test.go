package voice

import (
	"strings"
	"sync"
	"testing"
)

func TestVoiceEdgesR32BridgeMetricsAndConcurrentRace(t *testing.T) {
	ctrlCh := make(chan outFrame, 32)
	audioCh := make(chan outFrame, 32)
	writerDone := make(chan struct{})
	defer close(writerDone)

	cfg := Config{
		APIKey: strings.Repeat("v", 32),
		Model:  "gemini-2.0-flash-exp",
	}
	bridge := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
	defer bridge.Close()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			metrics := bridge.Metrics()
			if metrics.State == "" {
				t.Error("expected non-empty bridge state")
			}

			pcm := []byte{0x01, 0x02, 0x03, 0x04}
			bridge.sendBinaryForEpoch(pcm, uint64(idx))

			bo := bridge.reconnectBackoff(idx%10 + 1)
			if bo <= 0 {
				t.Errorf("expected positive backoff, got %v", bo)
			}
		}(i)
	}
	wg.Wait()
}
