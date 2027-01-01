package game

import (
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR207Comprehensive(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown"}
	for _, mode := range modes {
		s := CalculateScore(mode, 1*time.Second, 10*time.Second, 10)
		if s < 0 {
			t.Errorf("expected non-negative score for mode %s, got %d", mode, s)
		}
	}

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"207.0", "500"},
		Tolerance:       0.05,
	}
	if !IsOpenAnswerCorrect(qNum, "207.02") {
		t.Error("expected 207.02 to match 207.0 within tolerance 0.05")
	}
	if IsOpenAnswerCorrect(qNum, "invalid-num") {
		t.Error("expected false for invalid number")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Question R207", "Café"},
	}
	if !IsOpenAnswerCorrect(qText, "  question   r207  ") {
		t.Error("expected normalized text match")
	}
	if !IsOpenAnswerCorrect(qText, "cafe") {
		t.Error("expected accent-folded match for Café")
	}
}
