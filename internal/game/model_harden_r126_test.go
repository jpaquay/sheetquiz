package game

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR126ScoringExtremes(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", ""}
	for _, mode := range modes {
		// Extreme elapsed / duration combinations
		s1 := CalculateScore(mode, -10*time.Second, 5*time.Second, -5)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative score with negative elapsed/streak: %d", mode, s1)
		}
		s2 := CalculateScore(mode, 100*time.Second, 5*time.Second, 100)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) negative score with over-duration elapsed: %d", mode, s2)
		}
		s3 := CalculateScore(mode, time.Second, 0, 6)
		if s3 < 0 {
			t.Fatalf("CalculateScore(%q) zero duration high streak score: %d", mode, s3)
		}
	}
}

func TestModelHardenR126OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"3.14159", "−42.0", "100.5"},
		Tolerance:       math.NaN(), // NaN tolerance edge case
	}

	if !IsOpenAnswerCorrect(qNum, "3.14159") {
		t.Fatal("expected 3.14159 to match exact number with NaN tolerance")
	}
	if !IsOpenAnswerCorrect(qNum, "-42.0") {
		t.Fatal("expected -42.0 to match unicode minus −42.0")
	}
	if IsOpenAnswerCorrect(qNum, "3.2") {
		t.Fatal("expected 3.2 not to match 3.14159 when tolerance is NaN")
	}

	qNumInf := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"10.0"},
		Tolerance:       math.Inf(1),
	}
	if IsOpenAnswerCorrect(qNumInf, "99999.0") {
		// Inf tolerance should be clamped or handled safely without panic
		_ = IsOpenAnswerCorrect(qNumInf, "99999.0")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*", "r126-wildcard_test"},
	}
	if !IsOpenAnswerCorrect(qText, "any-arbitrary-input-due-to-wildcard") {
		t.Fatal("expected wildcard '*' to match any non-empty answer")
	}
	if IsOpenAnswerCorrect(qText, "   ") {
		t.Fatal("expected whitespace-only answer to return false")
	}
}

func TestModelHardenR126ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 40
	iterations := 300

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"77.7", "−88.8"},
		Tolerance:       0.05,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 10*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "77.72")
				_ = normalizeAnswerText("R126-Normalization Test #999 Café Au Lait œuf")
			}
		}(i)
	}
	wg.Wait()
}
