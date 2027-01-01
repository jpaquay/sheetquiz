package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR187Edges(t *testing.T) {
	// Test scoring modes with edge values
	modes := []string{"standard", "speed", "custom", "unknown_mode"}
	for _, m := range modes {
		score := CalculateScore(m, 1*time.Second, 10*time.Second, 5)
		if score < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", m, score)
		}
	}

	// Test open answer numeric tolerance matching
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"50.0"},
		Tolerance:       0.05,
	}
	if !IsOpenAnswerCorrect(qNum, "50.03") {
		t.Error("expected 50.03 to be correct within tolerance 0.05 of 50.0")
	}
	if IsOpenAnswerCorrect(qNum, "50.10") {
		t.Error("expected 50.10 to be outside tolerance 0.05")
	}

	// Test open answer text case-insensitivity and normalization
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Alpha Beta", "Élément"},
	}
	if !IsOpenAnswerCorrect(qText, "alpha beta") {
		t.Error("expected case-insensitive match for alpha beta")
	}
	if !IsOpenAnswerCorrect(qText, "element") {
		t.Error("expected diacritic-folded match for element")
	}
	if IsOpenAnswerCorrect(qText, "gamma") {
		t.Error("expected false for incorrect answer gamma")
	}
}
