package voice

import (
	"context"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceHardenR57ConfigAndHelpers(t *testing.T) {
	cfg := Config{
		APIKey: "dummy-token-r57",
		Model:  DefaultModel,
		Voice:  "Puck",
	}
	if !cfg.Enabled() {
		t.Errorf("expected config enabled")
	}

	if NormalizeVoice("unknown-voice") != DefaultVoice {
		t.Errorf("expected default voice fallback")
	}
	if NormalizeVoice("Aoede") != "Aoede" {
		t.Errorf("expected Aoede")
	}

	snap := game.QuestionSnapshot{
		Index:         0,
		Total:         1,
		Prompt:        "What is 2+2?",
		Type:          sheets.QuestionTypeMCQ,
		Options:       []string{"3", "4"},
		CorrectIndex:  1,
		CorrectAnswer: "4",
		Revealed:      true,
	}

	script := BuildQuestionScript(snap, "en")
	if script == "" {
		t.Errorf("expected non-empty question script")
	}

	revScript, err := BuildRevealScript(snap, "en")
	if err != nil || revScript == "" {
		t.Errorf("expected successful reveal script: %v", err)
	}

	frScript := BuildQuestionScript(snap, "fr")
	if frScript == "" {
		t.Errorf("expected non-empty French question script")
	}

	frRev, err := BuildRevealScript(snap, "fr")
	if err != nil || frRev == "" {
		t.Errorf("expected French reveal script: %v", err)
	}
}

func TestVoiceHardenR57BridgeMetricsAndTransitions(t *testing.T) {
	cfg := Config{
		APIKey:               "dummy-token-r57",
		ReconnectBaseBackoff: 10 * time.Millisecond,
		ReconnectMaxBackoff:  50 * time.Millisecond,
		Clock:                time.Now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			time.Sleep(1 * time.Millisecond)
			return nil
		},
	}
	ctrlCh := make(chan outFrame, 16)
	audioCh := make(chan outFrame, 16)
	writerDone := make(chan struct{})
	close(writerDone)

	bridge := newUpstreamBridge(cfg, ctrlCh, audioCh, writerDone)
	defer bridge.Close()

	if bridge.State() != StateIdle {
		t.Errorf("expected StateIdle, got %s", bridge.State())
	}

	metrics := bridge.Metrics()
	if metrics.State != StateIdle {
		t.Errorf("expected metrics state idle")
	}

	trans := bridge.Transitions()
	_ = trans

	pcm, err := decodeBoundedPCM16("", 1024)
	if err != nil || len(pcm) != 0 {
		t.Errorf("expected empty decode result")
	}

	aligned, carry := alignPCM16(nil, []byte{1, 2, 3})
	if len(aligned) != 2 || len(carry) != 1 {
		t.Errorf("unexpected PCM alignment result: aligned=%d, carry=%d", len(aligned), len(carry))
	}
}
