package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR114ScoringBoundaries(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown"}
	for _, mode := range modes {
		// Negative elapsed time
		s1 := CalculateScore(mode, -5*time.Second, 10*time.Second, 0)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative elapsed score: %d", mode, s1)
		}
		// Elapsed > duration
		s2 := CalculateScore(mode, 15*time.Second, 10*time.Second, 3)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) elapsed > duration score: %d", mode, s2)
		}
		// Extreme streak
		s3 := CalculateScore(mode, time.Second, 10*time.Second, 999)
		if s3 < 1000 {
			t.Fatalf("CalculateScore(%q) extreme streak score invalid: %d", mode, s3)
		}
	}
}

func TestModelHardenR114OpenAnswerParsing(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100", "200.5", "−50"}, // minus sign \u2212
		Tolerance:       0.1,
	}

	if !IsOpenAnswerCorrect(qNum, "200.48") {
		t.Fatal("expected 200.48 to match 200.5 within 0.1 tolerance")
	}
	if !IsOpenAnswerCorrect(qNum, "-50.05") {
		t.Fatal("expected -50.05 to match Unicode minus 50 within 0.1 tolerance")
	}
	if IsOpenAnswerCorrect(qNum, "NaN") {
		t.Fatal("expected NaN to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"café au lait", "Test-Target_123"},
	}
	if !IsOpenAnswerCorrect(qText, "cafe au lait") {
		t.Fatal("expected accented normalisation to match 'cafe au lait'")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Fatal("expected empty answer to return false")
	}
}

func TestModelHardenR114ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
	iterations := 150

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.0"},
		Tolerance:       0.01,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 5*time.Second, w%10)
				_ = IsOpenAnswerCorrect(qNum, "42.005")
				_ = normalizeAnswerText("R114-Stress_Test #123 Café au Lait")
			}
		}(i)
	}
	wg.Wait()
}
