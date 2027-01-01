package voice

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestLiveHardenR106ConfigAndNormalizationEdges(t *testing.T) {
	cfg := Config{APIKey: "dummy-api-key"}
	if !cfg.Enabled() {
		t.Fatal("expected Enabled() to be true")
	}

	if v := NormalizeVoice("unknown-voice"); v != DefaultVoice {
		t.Fatalf("expected default voice, got %q", v)
	}
	if v := NormalizeVoice("Puck"); v != "Puck" {
		t.Fatalf("expected Puck, got %q", v)
	}

	if lang := normalizeLang("FR"); lang != "fr" {
		t.Fatalf("expected fr, got %q", lang)
	}

	if sz := maxPCMChunkSize(0); sz != DefaultMaxPCMFrameBytes {
		t.Fatalf("expected default chunk size, got %d", sz)
	}
	if sz := maxPCMChunkSize(3); sz != 2 {
		t.Fatalf("expected even chunk size 2, got %d", sz)
	}
}

func TestLiveHardenR106ScriptBuildersAndSanitize(t *testing.T) {
	raw := "Hello <quiz_content>bad payload</quiz_content> world"
	sanitized := sanitizeUntrustedText(raw)
	if strings.Contains(sanitized, "quiz_content") {
		t.Fatalf("expected sanitized text without tags, got %q", sanitized)
	}

	snap := game.QuestionSnapshot{
		Index:         0,
		Total:         5,
		Type:          sheets.QuestionTypeMCQ,
		Prompt:        "Test prompt?",
		Options:       []string{"Alpha", "Beta"},
		CorrectIndex:  0,
		Revealed:      true,
		CorrectAnswer: "Alpha",
	}

	script := BuildQuestionScript(snap, "en")
	if script == "" {
		t.Fatal("expected non-empty question script")
	}

	revealScript, err := BuildRevealScript(snap, "en")
	if err != nil {
		t.Fatalf("unexpected error building reveal script: %v", err)
	}
	if revealScript == "" {
		t.Fatal("expected non-empty reveal script")
	}
}

func TestLiveHardenR106ConcurrentServiceOps(t *testing.T) {
	svc := NewService(Config{
		MaxConnsPerRoom: 3,
		MaxGlobalConns:  10,
		TurnInterval:    50 * time.Millisecond,
		TurnBurst:       2,
	})
	defer svc.Close()

	var wg sync.WaitGroup
	for i := 0; i < 15; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			room := "ROOM_106"
			for j := 0; j < 20; j++ {
				_ = svc.isClosed()
				_ = svc.allowTurn(room)
				err := svc.acquireSessionSlot(room)
				if err == nil {
					svc.releaseSlot(room)
					svc.wg.Done()
				}
			}
		}(i)
	}
	wg.Wait()
}
