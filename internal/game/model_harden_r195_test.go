package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR195Comprehensive(t *testing.T) {
	// Test CalculateScore edges
	modes := []string{"speed", "standard", "custom", ""}
	for _, m := range modes {
		for _, streak := range []int{0, 1, 5, 6, 12} {
			score1 := CalculateScore(m, -1*time.Second, 10*time.Second, streak)
			score2 := CalculateScore(m, 15*time.Second, 10*time.Second, streak)
			score3 := CalculateScore(m, 0, 0, streak)
			if score1 < 0 || score2 < 0 || score3 < 0 {
				t.Errorf("expected non-negative scores for mode %s streak %d", m, streak)
			}
		}
	}

	// Test IsOpenAnswerCorrect with numbers, tolerances, edge strings
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.5", "100"},
		Tolerance:       0.1,
	}
	if !IsOpenAnswerCorrect(qNum, "42.55") {
		t.Error("expected 42.55 within tolerance 0.1 of 42.5")
	}
	if IsOpenAnswerCorrect(qNum, "42.7") {
		t.Error("expected 42.7 outside tolerance 0.1")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Error("expected false for non-numeric input on number question")
	}

	// Test text questions with case, accents, whitespace, punctuation
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Hello World!", "Résumé"},
	}
	if !IsOpenAnswerCorrect(qText, "  hello  world  ") {
		t.Error("expected normalized match for Hello World!")
	}
	if !IsOpenAnswerCorrect(qText, "resume") {
		t.Error("expected accent-folded match for Resume")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected false for empty answer submission")
	}
}
