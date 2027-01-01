package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR175ScoringAndOpenAnswerEdges(t *testing.T) {
	// Test extreme and boundary scores
	if s := CalculateScore("standard", 10*time.Second, 10*time.Second, 0); s < 0 {
		t.Errorf("expected non-negative score, got %d", s)
	}
	if s := CalculateScore("speed", 0*time.Second, 15*time.Second, 10); s < 0 {
		t.Errorf("expected non-negative score for fast answer, got %d", s)
	}
	if s := CalculateScore("custom-unknown-mode", 5*time.Second, 10*time.Second, 1); s < 0 {
		t.Errorf("expected fallback score for unknown mode, got %d", s)
	}

	// Test IsOpenAnswerCorrect with accented text, folding, punctuation, and number tolerances
	q1 := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Café", "Naïve"},
	}
	if !IsOpenAnswerCorrect(q1, "cafe") {
		t.Error("expected accent folding match for 'cafe'")
	}
	if !IsOpenAnswerCorrect(q1, "naive") {
		t.Error("expected accent folding match for 'naive'")
	}

	q2 := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.5"},
		Tolerance:       0.2,
	}
	if !IsOpenAnswerCorrect(q2, "100.6") {
		t.Error("expected 100.6 to be within tolerance 0.2 of 100.5")
	}
	if IsOpenAnswerCorrect(q2, "101.0") {
		t.Error("expected 101.0 to be outside tolerance 0.2")
	}
}
