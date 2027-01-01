package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR84IsOpenAnswerExtendedEdgeCases(t *testing.T) {
	// Test wildcard '*'
	qWildcard := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*"},
	}
	if !IsOpenAnswerCorrect(qWildcard, "anything at all") {
		t.Fatal("wildcard * should match any answer")
	}

	// Test number tolerance with percentage or float range
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100"},
		Tolerance:       5.0,
	}
	if !IsOpenAnswerCorrect(qNum, "104.9") {
		t.Fatal("104.9 should be within tolerance 5.0 of 100")
	}
	if IsOpenAnswerCorrect(qNum, "105.1") {
		t.Fatal("105.1 should be outside tolerance 5.0 of 100")
	}

	// Test invalid number accepted answer fallback
	qBadAns := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"not-a-number", "50"},
		Tolerance:       1.0,
	}
	if !IsOpenAnswerCorrect(qBadAns, "50") {
		t.Fatal("should match valid fallback '50'")
	}
}

func TestModelHardenR84CalculateScoreModes(t *testing.T) {
	// Test different scoring modes and edge inputs
	modes := []string{"speed", "standard", "exact", "unknown"}
	for _, mode := range modes {
		s := CalculateScore(mode, time.Second, 10*time.Second, 5)
		if s <= 0 {
			t.Fatalf("CalculateScore(%q) = %d, expected positive score", mode, s)
		}
	}

	// Test zero duration or elapsed > duration
	s1 := CalculateScore("speed", 15*time.Second, 10*time.Second, 0)
	if s1 < 500 {
		t.Fatalf("CalculateScore with elapsed > duration = %d, expected >= 500", s1)
	}
}
