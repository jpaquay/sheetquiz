package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR167ScoringAndNormalizationEdges(t *testing.T) {
	// Test CalculateScore with standard and speed modes
	s1 := CalculateScore("standard", 2*time.Second, 10*time.Second, 7)
	if s1 < 1000 {
		t.Errorf("expected score >= 1000 with streak 7, got %d", s1)
	}

	s2 := CalculateScore("speed", -1*time.Second, 10*time.Second, 0)
	if s2 <= 0 {
		t.Errorf("expected positive speed score for negative elapsed, got %d", s2)
	}

	s3 := CalculateScore("speed", 25*time.Second, 10*time.Second, 10)
	if s3 < 0 {
		t.Errorf("unexpected negative score: %d", s3)
	}

	// Test IsOpenAnswerCorrect with numeric tolerance and special characters / accents
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.5"},
		Tolerance:       0.5,
	}
	if !IsOpenAnswerCorrect(qNum, "100.8") {
		t.Error("expected numeric answer within tolerance to be correct")
	}
	if IsOpenAnswerCorrect(qNum, "105.0") {
		t.Error("expected numeric answer outside tolerance to be incorrect")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Error("expected non-numeric answer to be incorrect")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Café œil", "ß", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "Cafe oe il") {
		t.Error("expected normalized accent-folded and ligature text match")
	}
	if !IsOpenAnswerCorrect(qText, "any-wildcard-match") {
		t.Error("expected wildcard '*' accepted answer to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("empty answer should not be correct")
	}

	// Test foldAccent and normalization directly or via edge cases
	folded := foldAccent('ü')
	if folded != 'u' {
		t.Errorf("foldAccent('ü') = %q, want 'u'", folded)
	}
	norm := normalizeAnswerText("  Hello — World! 123  ")
	if norm != "hello world 123" {
		t.Errorf("normalizeAnswerText = %q, want 'hello world 123'", norm)
	}
}
