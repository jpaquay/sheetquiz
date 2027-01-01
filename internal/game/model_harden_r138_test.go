package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR138ScoringEdgeCases(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", "", "speed"}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-10 * time.Second, -1 * time.Second, 0, 1 * time.Millisecond, 5 * time.Second, 20 * time.Second, 1000 * time.Second} {
			for _, duration := range []time.Duration{0, 10 * time.Second, 30 * time.Second} {
				for _, streak := range []int{-10, -1, 0, 1, 5, 10, 100} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) returned negative score: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR138OpenAnswerAndNormalization(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.0", "3.14159", "-7.5"},
		Tolerance:       0.02,
	}

	if !IsOpenAnswerCorrect(qNum, "42.01") {
		t.Error("expected 42.01 to match 42.0 within 0.02 tolerance")
	}
	if !IsOpenAnswerCorrect(qNum, "-7.49") {
		t.Error("expected -7.49 to match -7.5 within 0.02 tolerance")
	}
	if IsOpenAnswerCorrect(qNum, "50.0") {
		t.Error("expected 50.0 not to match")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Error("expected non-number string to return false for numeric question")
	}
	if IsOpenAnswerCorrect(qNum, "") {
		t.Error("expected empty string to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Schüsseldorf", "München", "*", "hello world"},
	}
	if !IsOpenAnswerCorrect(qText, "schusseldorf") {
		t.Error("expected accent-folded match for schusseldorf vs Schüsseldorf")
	}
	if !IsOpenAnswerCorrect(qText, "munchen") {
		t.Error("expected accent-folded match for munchen vs München")
	}
	if !IsOpenAnswerCorrect(qText, "anything-goes-here") {
		t.Error("expected wildcard '*' to match arbitrary text")
	}
	if !IsOpenAnswerCorrect(qText, "  HELLO   WORLD! ") {
		t.Error("expected normalized match for hello world")
	}
	if IsOpenAnswerCorrect(sheets.QuestionSpec{Type: sheets.QuestionTypeMCQ}, "foo") {
		t.Error("expected false for non-open-answer question type")
	}

	normalized := normalizeAnswerText("   Test R138 — Café & Façade 123!@#   ")
	if normalized == "" {
		t.Error("expected non-empty normalized text")
	}
}

func TestModelHardenR138ConcurrentModelStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 200

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.0", "200.0"},
		Tolerance:       0.1,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"test-r138", "example"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 15*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "100.05")
				_ = IsOpenAnswerCorrect(qText, "TEST-R138")
				_ = normalizeAnswerText("R138 Concurrent Stress Test String #999 — Café")
			}
		}(i)
	}
	wg.Wait()
}
