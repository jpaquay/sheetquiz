package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR203Comprehensive(t *testing.T) {
	// Test CalculateScore with edge values and diverse modes
	modes := []string{"standard", "speed", "custom", "unknown"}
	for _, mode := range modes {
		s := CalculateScore(mode, 2*time.Second, 10*time.Second, 5)
		if s < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", mode, s)
		}
	}

	// Test IsOpenAnswerCorrect with number type and tolerances
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.0", "100"},
		Tolerance:       0.01,
	}
	if !IsOpenAnswerCorrect(qNum, "42.005") {
		t.Error("expected 42.005 to match 42.0 within tolerance 0.01")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Error("expected non-numeric answer submission to return false")
	}

	// Test IsOpenAnswerCorrect with text type, accent folding, and punctuation normalization
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Hello World!", "Résumé"},
	}
	if !IsOpenAnswerCorrect(qText, "  hello   world  ") {
		t.Error("expected normalized text match for Hello World!")
	}
	if !IsOpenAnswerCorrect(qText, "resume") {
		t.Error("expected accent-folded match for Résumé")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected false for empty answer submission")
	}
}
