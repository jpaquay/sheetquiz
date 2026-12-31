package voice

import (
	"strings"
	"sync"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceEdgesR21ServiceAndRace(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("g", 32),
	}
	svc := NewService(cfg)
	if svc == nil {
		t.Fatalf("expected non-nil service")
	}
	defer svc.Close()

	if !cfg.Enabled() {
		t.Error("expected config to be enabled with API key")
	}

	snap := game.QuestionSnapshot{
		Index:   0,
		Total:   1,
		Type:    sheets.QuestionTypeMCQ,
		Prompt:  "Test prompt?",
		Options: []string{"A", "B"},
	}

	// Concurrent stress race test on voice service methods
	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = cfg.Enabled()
			_ = NormalizeVoice("en")
			_ = SystemInstruction("en")
			_ = SystemInstructionForVoice("en", "female")
			_ = BuildQuestionScript(snap, "en")
			_, _ = BuildRevealScript(snap, "en")
		}()
	}
	wg.Wait()
}
