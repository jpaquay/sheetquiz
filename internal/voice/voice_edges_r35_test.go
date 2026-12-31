package voice

import (
	"strings"
	"sync"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/game"
)

func TestVoiceEdgesR35BridgeAndServiceAdvancedRace(t *testing.T) {
	t.Run("bridge_metrics_state_and_backoff", func(t *testing.T) {
		ctrlCh := make(chan outFrame, 64)
		audioCh := make(chan outFrame, 64)
		writerDone := make(chan struct{})
		defer close(writerDone)

		cfg := Config{
			APIKey: strings.Repeat("k", 32),
			Model:  "gemini-2.0-flash-exp",
		}
		bridge := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
		defer bridge.Close()

		var wg sync.WaitGroup
		for i := 0; i < 32; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				st := bridge.State()
				if st == "" {
					t.Error("expected non-empty bridge state")
				}
				metrics := bridge.Metrics()
				if metrics.State == "" {
					t.Error("expected non-empty metrics state")
				}
				bo := bridge.reconnectBackoff(idx%8 + 1)
				if bo <= 0 {
					t.Errorf("expected positive backoff, got %v", bo)
				}

				pcm := []byte{0x00, 0x01, 0x02, 0x03}
				bridge.sendBinaryForEpoch(pcm, uint64(idx))
			}(i)
		}
		wg.Wait()
	})

	t.Run("service_slots_and_script_generation", func(t *testing.T) {
		cfg := Config{
			APIKey: strings.Repeat("a", 32),
		}
		svc := NewService(cfg)
		defer svc.Close()

		roomCode := strings.Repeat("ABC", 2)
		if err := svc.acquireSlot(roomCode); err != nil {
			t.Fatalf("acquireSlot failed: %v", err)
		}
		if !svc.allowTurn(roomCode) {
			t.Error("expected allowTurn true")
		}
		svc.releaseSlot(roomCode)

		qSnap := game.QuestionSnapshot{
			Index:   0,
			Total:   5,
			Prompt:  strings.Repeat("Question-R35", 2),
			Options: []string{strings.Repeat("OptA", 1), strings.Repeat("OptB", 1)},
		}

		script := BuildQuestionScript(qSnap, "en")
		if script == "" {
			t.Error("expected non-empty question script")
		}

		scriptOpts := BuildQuestionScriptWithOptions(qSnap, "en", true)
		if scriptOpts == "" {
			t.Error("expected non-empty options script")
		}
	})
}
