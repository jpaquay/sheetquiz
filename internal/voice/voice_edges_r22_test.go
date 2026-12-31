package voice

import (
	"strings"
	"sync"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceEdgesR22BridgeAndSpeak(t *testing.T) {
	cfg := Config{
		APIKey: strings.Repeat("v", 32),
	}
	svc := NewService(cfg)
	if svc == nil {
		t.Fatalf("expected non-nil service")
	}
	defer svc.Close()

	snap := game.QuestionSnapshot{
		Index:   0,
		Total:   1,
		Type:    sheets.QuestionTypeMCQ,
		Prompt:  "Voice edge test prompt?",
		Options: []string{"Yes", "No"},
	}

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = NormalizeVoice("en-US")
			_ = SystemInstruction("en")
			_ = SystemInstructionForVoice("en", "male")
			_ = BuildQuestionScript(snap, "en")
			_, _ = BuildRevealScript(snap, "en")
		}(i)
	}
	wg.Wait()
}
