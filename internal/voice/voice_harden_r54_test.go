package voice

import (
	"testing"
	"time"
)

func TestVoiceHardenR54ReconnectBackoffAndHelpers(t *testing.T) {
	bridge := &upstreamBridge{
		cfg: Config{
			ReconnectBaseBackoff: 100 * time.Millisecond,
			ReconnectMaxBackoff:  2 * time.Second,
		},
	}

	t.Run("backoff_computation", func(t *testing.T) {
		if d := bridge.reconnectBackoff(-1); d != 100*time.Millisecond {
			t.Errorf("expected base backoff, got %v", d)
		}
		if d := bridge.reconnectBackoff(0); d != 100*time.Millisecond {
			t.Errorf("expected base backoff, got %v", d)
		}
		if d := bridge.reconnectBackoff(1); d != 200*time.Millisecond {
			t.Errorf("expected 200ms, got %v", d)
		}
		if d := bridge.reconnectBackoff(10); d != 2*time.Second {
			t.Errorf("expected capped max backoff 2s, got %v", d)
		}
	})

	t.Run("normalize_voice", func(t *testing.T) {
		if v := NormalizeVoice("Puck"); v != "Puck" {
			t.Errorf("expected Puck, got %q", v)
		}
		if v := NormalizeVoice(""); v != DefaultVoice {
			t.Errorf("expected DefaultVoice %q, got %q", DefaultVoice, v)
		}
	})
}
