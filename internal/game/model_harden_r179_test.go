package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR179ScoringAndOpenAnswerEdges(t *testing.T) {
	// Scoring tests across all modes and edge durations
	modes := []string{"standard", "speed", "custom", ""}
	for _, m := range modes {
		s1 := CalculateScore(m, 5*time.Second, 10*time.Second, 2)
		if s1 < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", m, s1)
		}
		s2 := CalculateScore(m, 0, 10*time.Second, 0)
		if s2 < 0 {
			t.Errorf("expected non-negative score for zero elapsed, got %d", s2)
		}
		s3 := CalculateScore(m, 15*time.Second, 10*time.Second, 5) // elapsed > duration
		if s3 < 0 {
			t.Errorf("expected non-negative score for elapsed > duration, got %d", s3)
		}
	}

	// Open answer correctness tests with tolerance, normalization, and accent folding
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"50.0"},
		Tolerance:       0.05,
	}
	if !IsOpenAnswerCorrect(qNum, "50.02") {
		t.Error("expected 50.02 to be within tolerance 0.05 of 50.0")
	}
	if IsOpenAnswerCorrect(qNum, "50.2") {
		t.Error("expected 50.2 to be outside tolerance 0.05")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Café-Au-Lait", "München"},
	}
	if !IsOpenAnswerCorrect(qText, "cafe au lait") {
		t.Error("expected normalized accent folding match for cafe au lait")
	}
	if !IsOpenAnswerCorrect(qText, "munchen") {
		t.Error("expected normalized accent folding match for munchen")
	}
}
