package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR183ScoringAndAnswers(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown"}
	for _, m := range modes {
		score := CalculateScore(m, 2*time.Second, 10*time.Second, 3)
		if score < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", m, score)
		}
	}

	// Test open answer verification
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.0"},
		Tolerance:       0.01,
	}
	if !IsOpenAnswerCorrect(qNum, "100.005") {
		t.Error("expected 100.005 to be within tolerance 0.01 of 100.0")
	}
	if IsOpenAnswerCorrect(qNum, "101.0") {
		t.Error("expected 101.0 to be outside tolerance")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Hello World", "Schön"},
	}
	if !IsOpenAnswerCorrect(qText, "hello world") {
		t.Error("expected case insensitive match for hello world")
	}
	if !IsOpenAnswerCorrect(qText, "schon") {
		t.Error("expected accent-folded match for schon")
	}
}
