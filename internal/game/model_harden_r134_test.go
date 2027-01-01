package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR134ScoringBoundaries(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", ""}
	for _, mode := range modes {
		for _, elapsed := range []time.Duration{-time.Second, 0, 5 * time.Second, 15 * time.Second, 100 * time.Second} {
			for _, streak := range []int{-5, 0, 1, 3, 6, 12} {
				score := CalculateScore(mode, elapsed, 10*time.Second, streak)
				if score < 0 {
					t.Fatalf("CalculateScore(%q, %v, 10s, %d) produced negative score: %d", mode, elapsed, streak, score)
				}
			}
		}
	}
}

func TestModelHardenR134OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"3.14159", "2.71828"},
		Tolerance:       0.001,
	}

	if !IsOpenAnswerCorrect(qNum, "3.142") {
		t.Fatal("expected 3.142 to match within tolerance 0.001")
	}
	if IsOpenAnswerCorrect(qNum, "3.150") {
		t.Fatal("expected 3.150 not to match")
	}
	if IsOpenAnswerCorrect(qNum, "") {
		t.Fatal("expected empty answer to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"café", "naïve", "*"},
	}
	if !IsOpenAnswerCorrect(qText, "cafe") {
		t.Fatal("expected accent-folded 'cafe' to match 'café'")
	}
	if !IsOpenAnswerCorrect(qText, "anything-else") {
		t.Fatal("expected wildcard '*' to match arbitrary text")
	}
}

func TestModelHardenR134ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 50
	iterations := 300

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.0", "100.5"},
		Tolerance:       0.05,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 20*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "42.01")
				_ = normalizeAnswerText("R134 Stress Normalization Test #999 — Über Café & Façade œuf")
			}
		}(i)
	}
	wg.Wait()
}
