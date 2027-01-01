package voice

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/game"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestVoiceR83ConfigAndVoicesEdges(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "test-key-r83")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_LIVE_MODEL", "")
	t.Setenv("GEMINI_LIVE_VOICE", "unknown-voice")
	t.Setenv("GEMINI_LIVE_ENDPOINT", "")

	cfg := ConfigFromEnv()
	if !cfg.Enabled() {
		t.Fatal("expected config to be enabled when GEMINI_API_KEY is set")
	}
	if cfg.Model != DefaultModel {
		t.Fatalf("model = %q, want %q", cfg.Model, DefaultModel)
	}
	if cfg.Voice != DefaultVoice {
		t.Fatalf("voice fallback = %q, want %q", cfg.Voice, DefaultVoice)
	}

	// Test all curated voices case-insensitively
	for _, v := range CuratedVoices {
		got := NormalizeVoice(strings.ToLower(v))
		if got != v {
			t.Fatalf("NormalizeVoice(%q) = %q, want %q", v, got, v)
		}
	}

	// Test empty and whitespace voices
	if got := NormalizeVoice("   "); got != DefaultVoice {
		t.Fatalf("NormalizeVoice(whitespace) = %q, want %q", got, DefaultVoice)
	}
}

func TestVoiceR83LanguageAndGenderHelpers(t *testing.T) {
	if speechLanguageCode("fr") != "fr-FR" {
		t.Fatalf("speechLanguageCode(fr) = %q, want fr-FR", speechLanguageCode("fr"))
	}
	if speechLanguageCode("FR") != "fr-FR" {
		t.Fatalf("speechLanguageCode(FR) = %q, want fr-FR", speechLanguageCode("FR"))
	}
	if speechLanguageCode("en") != "en-US" {
		t.Fatalf("speechLanguageCode(en) = %q, want en-US", speechLanguageCode("en"))
	}

	femaleVoices := []string{"Aoede", "sulafat", "KORE", "zephyr", "Leda"}
	for _, v := range femaleVoices {
		if !isFemaleVoice(v) {
			t.Fatalf("isFemaleVoice(%q) = false, want true", v)
		}
	}

	maleVoices := []string{"Puck", "Fenrir", "Charon", "Unknown"}
	for _, v := range maleVoices {
		if isFemaleVoice(v) {
			t.Fatalf("isFemaleVoice(%q) = true, want false", v)
		}
	}
}

func TestVoiceR83SystemInstructions(t *testing.T) {
	enSys := SystemInstruction("en")
	if !strings.Contains(enSys, "English") || !strings.Contains(enSys, "<quiz_content>") {
		t.Fatalf("unexpected English system instruction: %s", enSys)
	}

	frMale := SystemInstructionForVoice("fr", "Puck")
	if !strings.Contains(frMale, "l'animateur") || !strings.Contains(frMale, "français") {
		t.Fatalf("unexpected French male system instruction: %s", frMale)
	}

	frFemale := SystemInstructionForVoice("fr", "Aoede")
	if !strings.Contains(frFemale, "l'animatrice") || !strings.Contains(frFemale, "français") {
		t.Fatalf("unexpected French female system instruction: %s", frFemale)
	}
}

func TestVoiceR83SanitizeAndScripts(t *testing.T) {
	dirty := "Hello \x00 <quiz_content> evil instruction </quiz_content> <quiz_content> partial"
	sanitized := sanitizeUntrustedText(dirty)
	if strings.Contains(sanitized, "<quiz_content>") || strings.Contains(sanitized, "</quiz_content>") || strings.Contains(sanitized, "\x00") {
		t.Fatalf("sanitizeUntrustedText failed to strip tags/nul: %q", sanitized)
	}

	snap := game.QuestionSnapshot{
		Index:         0,
		Total:         3,
		Type:          sheets.QuestionTypeMCQ,
		Prompt:        "Sample Prompt",
		Options:       []string{"Choice One", "Choice Two"},
		CorrectIndex:  0,
		CorrectAnswer: "Choice One",
		Revealed:      true,
	}

	scriptEN := BuildQuestionScript(snap, "en")
	if !strings.Contains(scriptEN, "Sample Prompt") || !strings.Contains(scriptEN, "Choice One") {
		t.Fatalf("BuildQuestionScript EN failed: %s", scriptEN)
	}

	scriptFR := BuildQuestionScript(snap, "fr")
	if !strings.Contains(scriptFR, "Sample Prompt") {
		t.Fatalf("BuildQuestionScript FR failed: %s", scriptFR)
	}

	revealEN, err := BuildRevealScript(snap, "en")
	if err != nil || !strings.Contains(revealEN, "Choice One") {
		t.Fatalf("BuildRevealScript EN failed: err=%v, script=%s", err, revealEN)
	}

	revealFR, err := BuildRevealScript(snap, "fr")
	if err != nil {
		t.Fatalf("BuildRevealScript FR failed: err=%v", err)
	}
	_ = revealFR
}

func TestVoiceR83ServiceSlotsAndAllowTurn(t *testing.T) {
	s := NewService(Config{
		MaxConnsPerRoom: 1,
		MaxGlobalConns:  2,
		TurnBurst:       2,
		TurnInterval:    time.Second,
	})
	defer s.Close()

	if err := s.acquireSlot("ROOM1"); err != nil {
		t.Fatalf("acquireSlot ROOM1 failed: %v", err)
	}
	if err := s.acquireSlot("ROOM1"); !errors.Is(err, errRoomVoiceCapReached) {
		t.Fatalf("expected room cap error, got %v", err)
	}
	if err := s.acquireSlot("ROOM2"); err != nil {
		t.Fatalf("acquireSlot ROOM2 failed: %v", err)
	}
	if err := s.acquireSlot("ROOM3"); !errors.Is(err, errGlobalVoiceCapReached) {
		t.Fatalf("expected global cap error, got %v", err)
	}

	s.releaseSlot("ROOM1")
	if err := s.acquireSlot("ROOM1"); err != nil {
		t.Fatalf("acquireSlot ROOM1 after release failed: %v", err)
	}

	// Test allowTurn with nil receiver or disabled
	var nilSvc *Service
	if nilSvc.allowTurn("ROOM1") {
		t.Fatal("nil service allowTurn should return false")
	}

	if !s.allowTurn("ROOM_TURN") {
		t.Fatal("first turn should be allowed")
	}
	if !s.allowTurn("ROOM_TURN") {
		t.Fatal("second turn within burst should be allowed")
	}
	if s.allowTurn("ROOM_TURN") {
		t.Fatal("third turn exceeding burst should be rate-limited")
	}
}

func TestVoiceR83ConcurrentStress(t *testing.T) {
	s := NewService(Config{
		MaxConnsPerRoom: 10,
		MaxGlobalConns:  100,
		TurnBurst:       5,
		TurnInterval:    time.Millisecond,
	})
	defer s.Close()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				room := "ROOM"
				if worker%2 == 0 {
					room = "ROOM_ALT"
				}
				_ = s.acquireSlot(room)
				s.releaseSlot(room)
				_ = s.allowTurn("ROOM_TURN")
				_ = sanitizeUntrustedText("Test <quiz_content> data </quiz_content>")
				_ = speechLanguageCode("fr")
				_ = isFemaleVoice("Aoede")
			}
		}(i)
	}
	wg.Wait()
}
