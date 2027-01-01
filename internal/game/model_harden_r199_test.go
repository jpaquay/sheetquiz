package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR199EdgeCoverage(t *testing.T) {
	// CalculateScore edge testing
	modes := []string{"speed", "standard", "custom", "unknown"}
	for _, m := range modes {
		for _, streak := range []int{-2, 0, 1, 10, 50} {
			s1 := CalculateScore(m, -5*time.Second, 15*time.Second, streak)
			s2 := CalculateScore(m, 20*time.Second, 15*time.Second, streak)
			s3 := CalculateScore(m, 0, 0, streak)
			if s1 < 0 || s2 < 0 || s3 < 0 {
				t.Errorf("CalculateScore produced negative score for mode=%s streak=%d", m, streak)
			}
		}
	}

	// IsOpenAnswerCorrect number tolerance edges
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"10.5", "100"},
		Tolerance:       0.05,
	}
	if !IsOpenAnswerCorrect(qNum, "10.52") {
		t.Error("expected 10.52 to match 10.5 within tolerance 0.05")
	}
	if IsOpenAnswerCorrect(qNum, "10.6") {
		t.Error("expected 10.6 to not match 10.5 within tolerance 0.05")
	}
	if IsOpenAnswerCorrect(qNum, "abc") {
		t.Error("expected false for non-numeric answer on number question")
	}

	// IsOpenAnswerCorrect text normalization, accents, punctuation, casing
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Test Answer!", "Café"},
	}
	if !IsOpenAnswerCorrect(qText, "  test  answer  ") {
		t.Error("expected normalized match for Test Answer!")
	}
	if !IsOpenAnswerCorrect(qText, "cafe") {
		t.Error("expected accent folded match for Cafe")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected false for empty submission on text question")
	}
}
