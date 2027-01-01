package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR142ScoringBoundaryEdges(t *testing.T) {
	modes := []string{"standard", "speed", "custom", "", "unknown-mode"}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-5 * time.Second, 0, 500 * time.Millisecond, 15 * time.Second, 999 * time.Second} {
			for _, duration := range []time.Duration{0, 10 * time.Second, 60 * time.Second} {
				for _, streak := range []int{-5, 0, 1, 2, 5, 10, 50} {
					score := CalculateScore(mode, elapsed, duration, streak)
					if score < 0 {
						t.Errorf("CalculateScore(%q, %v, %v, %d) produced negative score: %d", mode, elapsed, duration, streak, score)
					}
				}
			}
		}
	}
}

func TestModelHardenR142OpenAnswerNormalizationEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.5", "-42.0", "0.0"},
		Tolerance:       0.05,
	}

	if !IsOpenAnswerCorrect(qNum, "100.52") {
		t.Error("expected 100.52 to match 100.5 within tolerance 0.05")
	}
	if !IsOpenAnswerCorrect(qNum, "-41.97") {
		t.Error("expected -41.97 to match -42.0 within tolerance 0.05")
	}
	if IsOpenAnswerCorrect(qNum, "150.0") {
		t.Error("expected 150.0 not to match")
	}
	if IsOpenAnswerCorrect(qNum, "abc") {
		t.Error("expected non-numeric string for numeric question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Déjà Vu", "Größe", "*", "r142 test"},
	}
	if !IsOpenAnswerCorrect(qText, "deja vu") {
		t.Error("expected accent-folded match for deja vu vs Déjà Vu")
	}
	if !IsOpenAnswerCorrect(qText, "grosse") {
		t.Error("expected folded match for grosse vs Größe")
	}
	if !IsOpenAnswerCorrect(qText, "random-string-wildcard") {
		t.Error("expected wildcard '*' to match any non-empty answer")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Error("expected empty string to return false")
	}

	norm := normalizeAnswerText("   R142 — Test & Café 123!@#   ")
	if norm == "" {
		t.Error("expected non-empty normalized string")
	}
}

func TestModelHardenR142ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 40
	iterations := 250

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"10.0", "20.0"},
		Tolerance:       0.1,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r142-stress", "*"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 20*time.Second, w%12)
				_ = IsOpenAnswerCorrect(qNum, "10.05")
				_ = IsOpenAnswerCorrect(qText, "R142-STRESS")
				_ = normalizeAnswerText("R142 Concurrent Stress #888 — Façade")
			}
		}(i)
	}
	wg.Wait()
}
