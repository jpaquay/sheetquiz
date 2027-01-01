package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR146ScoringAndEdgeCases(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown", ""}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-2 * time.Second, 0, 100 * time.Millisecond, 10 * time.Second, 500 * time.Second} {
			for _, duration := range []time.Duration{0, 15 * time.Second, 60 * time.Second} {
				for _, streak := range []int{-2, 0, 1, 3, 10, 100} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) returned negative: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR146OpenAnswerAndNormalization(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"750.0", "-123.45"},
		Tolerance:       0.1,
	}

	if !IsOpenAnswerCorrect(qNum, "750.08") {
		t.Error("expected 750.08 to match 750.0 within tolerance 0.1")
	}
	if !IsOpenAnswerCorrect(qNum, "-123.4") {
		t.Error("expected -123.4 to match -123.45 within tolerance 0.1")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Error("expected non-number to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Enterprise", "Café", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "enterprise") {
		t.Error("expected case-insensitive / accent-folded match for enterprise")
	}
	if !IsOpenAnswerCorrect(qText, "cafe") {
		t.Error("expected accent-folded match for cafe vs Café")
	}
	if !IsOpenAnswerCorrect(qText, "any-wildcard-test") {
		t.Error("expected wildcard '*' to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected empty string to return false")
	}

	norm := normalizeAnswerText("  R146 — Test & Café 999!@#  ")
	if norm == "" {
		t.Error("expected normalized non-empty string")
	}
}

func TestModelHardenR146ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 200

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.0"},
		Tolerance:       0.5,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r146-stress", "*"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("standard", time.Duration(j)*time.Millisecond, 30*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "100.2")
				_ = IsOpenAnswerCorrect(qText, "R146-STRESS")
				_ = normalizeAnswerText("R146 Concurrent Stress #777 — Résumé")
			}
		}(i)
	}
	wg.Wait()
}
