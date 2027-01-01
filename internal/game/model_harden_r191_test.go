package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR191Edges(t *testing.T) {
	// Test scoring modes with edge values and streaks
	modes := []string{"standard", "speed", "custom", "unknown"}
	for _, m := range modes {
		score := CalculateScore(m, 5*time.Second, 15*time.Second, 3)
		if score < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", m, score)
		}
	}

	// Test open answer numeric tolerance matching with edge cases
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.0"},
		Tolerance:       0.01,
	}
	if !IsOpenAnswerCorrect(qNum, "100.005") {
		t.Error("expected 100.005 to be within tolerance 0.01 of 100.0")
	}
	if IsOpenAnswerCorrect(qNum, "100.05") {
		t.Error("expected 100.05 to be outside tolerance 0.01")
	}

	// Test open answer text case-insensitivity, normalization, and accent folding
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Sample Answer", "Café"},
	}
	if !IsOpenAnswerCorrect(qText, "sample answer") {
		t.Error("expected case-insensitive match for sample answer")
	}
	if !IsOpenAnswerCorrect(qText, "cafe") {
		t.Error("expected accent-folded match for cafe")
	}
	if IsOpenAnswerCorrect(qText, "wrong-answer") {
		t.Error("expected false for incorrect answer")
	}
}
