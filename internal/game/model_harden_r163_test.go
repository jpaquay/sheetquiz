package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR163AccentFoldingAndScoringEdges(t *testing.T) {
	folded1 := foldAccent('é')
	if folded1 != 'e' {
		t.Errorf("foldAccent('é') = %q, want 'e'", folded1)
	}
	folded2 := foldAccent('Z')
	if folded2 != 'Z' {
		t.Errorf("foldAccent('Z') = %q, want 'Z'", folded2)
	}

	// Test CalculateScore with zero or negative duration/elapsed
	s1 := CalculateScore("unknown-mode", 0, 0, 5)
	if s1 < 0 {
		t.Errorf("unexpected negative score: %d", s1)
	}

	s2 := CalculateScore("standard", 10*time.Second, 5*time.Second, -1)
	if s2 < 0 {
		t.Errorf("unexpected negative score: %d", s2)
	}

	q := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"test-r163"},
	}
	if !IsOpenAnswerCorrect(q, "TEST-R163") {
		t.Error("expected case insensitive match")
	}
}
