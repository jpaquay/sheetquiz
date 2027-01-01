package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR158ScoringVariations(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown", ""}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-5 * time.Second, 0, 250 * time.Millisecond, 20 * time.Second, 100 * time.Second} {
			for _, duration := range []time.Duration{0, 20 * time.Second, 60 * time.Second} {
				for _, streak := range []int{-10, 0, 1, 5, 50, 500} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) returned negative: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR158OpenAnswerAndNormalization(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"158.0", "-25.25"},
		Tolerance:       0.05,
	}

	if !IsOpenAnswerCorrect(qNum, "158.02") {
		t.Error("expected 158.02 to match 158.0 within tolerance 0.05")
	}
	if !IsOpenAnswerCorrect(qNum, "-25.26") {
		t.Error("expected -25.26 to match -25.25 within tolerance 0.05")
	}
	if IsOpenAnswerCorrect(qNum, "bad-number") {
		t.Error("expected bad-number for number question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"RoundOneFiftyEight", "Harden-R158", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "roundonefiftyeight") {
		t.Error("expected case-insensitive match")
	}
	if !IsOpenAnswerCorrect(qText, "harden-r158") {
		t.Error("expected exact match")
	}
	if !IsOpenAnswerCorrect(qText, "any-wildcard") {
		t.Error("expected wildcard '*' to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected empty string to return false")
	}

	norm := normalizeAnswerText("  R158 — Model & Verification #158!@#  ")
	if norm == "" {
		t.Error("expected normalized non-empty string")
	}
}

func TestModelHardenR158ConcurrentHeavyWork(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 200

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"158.0"},
		Tolerance:       0.1,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r158-heavy", "*"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 25*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "158.02")
				_ = IsOpenAnswerCorrect(qText, "R158-HEAVY")
				_ = normalizeAnswerText("R158 Model Concurrent Heavy Test — Résumé")
			}
		}(i)
	}
	wg.Wait()
}
