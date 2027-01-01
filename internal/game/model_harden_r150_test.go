package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR150ScoringBoundaries(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "unknown", ""}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-5 * time.Second, 0, 50 * time.Millisecond, 20 * time.Second, 1000 * time.Second} {
			for _, duration := range []time.Duration{0, 10 * time.Second, 60 * time.Second} {
				for _, streak := range []int{-10, 0, 1, 5, 20, 500} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) returned negative: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR150OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"150.0", "-99.9"},
		Tolerance:       0.2,
	}

	if !IsOpenAnswerCorrect(qNum, "150.15") {
		t.Error("expected 150.15 to match 150.0 within tolerance 0.2")
	}
	if !IsOpenAnswerCorrect(qNum, "-99.8") {
		t.Error("expected -99.8 to match -99.9 within tolerance 0.2")
	}
	if IsOpenAnswerCorrect(qNum, "abc") {
		t.Error("expected non-numeric string for number question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"RoundOneFifty", "Café-R150", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "roundonefifty") {
		t.Error("expected case-insensitive match")
	}
	if !IsOpenAnswerCorrect(qText, "cafe-r150") {
		t.Error("expected accent folding match")
	}
	if !IsOpenAnswerCorrect(qText, "random-wildcard-check") {
		t.Error("expected wildcard '*' to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected empty string to return false")
	}

	norm := normalizeAnswerText("  R150 — Model & Stress #150!@#  ")
	if norm == "" {
		t.Error("expected normalized non-empty string")
	}
}

func TestModelHardenR150ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 35
	iterations := 250

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"150.0"},
		Tolerance:       0.1,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r150-stress", "*"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 20*time.Second, w%15)
				_ = IsOpenAnswerCorrect(qNum, "150.05")
				_ = IsOpenAnswerCorrect(qText, "R150-STRESS")
				_ = normalizeAnswerText("R150 Model Concurrent Stress Test #999 — Résumé")
			}
		}(i)
	}
	wg.Wait()
}
