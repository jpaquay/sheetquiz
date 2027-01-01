package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR154ScoringExtremes(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown", ""}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-2 * time.Second, 0, 100 * time.Millisecond, 15 * time.Second, 500 * time.Second} {
			for _, duration := range []time.Duration{0, 15 * time.Second, 60 * time.Second} {
				for _, streak := range []int{-5, 0, 1, 10, 100, 999} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) returned negative: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR154OpenAnswerNormalization(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"154.0", "-50.5"},
		Tolerance:       0.1,
	}

	if !IsOpenAnswerCorrect(qNum, "154.05") {
		t.Error("expected 154.05 to match 154.0 within tolerance 0.1")
	}
	if !IsOpenAnswerCorrect(qNum, "-50.48") {
		t.Error("expected -50.48 to match -50.5 within tolerance 0.1")
	}
	if IsOpenAnswerCorrect(qNum, "invalid-num") {
		t.Error("expected invalid-num for number question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"RoundOneFiftyFour", "Harden-R154", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "roundonefiftyfour") {
		t.Error("expected case-insensitive match")
	}
	if !IsOpenAnswerCorrect(qText, "harden-r154") {
		t.Error("expected exact match")
	}
	if !IsOpenAnswerCorrect(qText, "any-wildcard-match") {
		t.Error("expected wildcard '*' to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected empty string to return false")
	}

	norm := normalizeAnswerText("  R154 — Model & Verification #154!@#  ")
	if norm == "" {
		t.Error("expected normalized non-empty string")
	}
}

func TestModelHardenR154ConcurrentHeavyWork(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 200

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"154.0"},
		Tolerance:       0.1,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r154-heavy", "*"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("standard", time.Duration(j)*time.Millisecond, 25*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "154.02")
				_ = IsOpenAnswerCorrect(qText, "R154-HEAVY")
				_ = normalizeAnswerText("R154 Model Concurrent Heavy Test — Résumé")
			}
		}(i)
	}
	wg.Wait()
}
