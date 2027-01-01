package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR171ScoringAndOpenAnswerEdges(t *testing.T) {
	// Test various scoring modes and edge inputs
	modes := []string{"standard", "speed", "unknown"}
	for _, m := range modes {
		s := CalculateScore(m, 5*time.Second, 10*time.Second, 3)
		if s < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", m, s)
		}
	}

	// Edge elapsed times
	if CalculateScore("standard", 0, 0, 0) < 0 {
		t.Error("negative score for zero duration")
	}
	if CalculateScore("speed", 100*time.Second, 10*time.Second, 5) < 0 {
		t.Error("negative score for elapsed > duration")
	}

	// Open answers with numeric tolerance, multiple accepted answers, accents, symbols
	q := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.0"},
		Tolerance:       0.1,
	}
	if !IsOpenAnswerCorrect(q, "42.05") {
		t.Error("expected 42.05 to be within tolerance 0.1 of 42.0")
	}
	if IsOpenAnswerCorrect(q, "42.2") {
		t.Error("expected 42.2 to be outside tolerance 0.1")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Test-Answer", "Alpha Omega"},
	}
	if !IsOpenAnswerCorrect(qText, "test answer") {
		t.Error("expected case-insensitive, normalized match")
	}
	if !IsOpenAnswerCorrect(qText, "Alpha Omega") {
		t.Error("expected normalized text match")
	}
}
