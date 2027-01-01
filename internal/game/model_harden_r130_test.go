package game

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR130ScoringExtremes(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", ""}
	for _, mode := range modes {
		s1 := CalculateScore(mode, -5*time.Second, 10*time.Second, -2)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative score: %d", mode, s1)
		}
		s2 := CalculateScore(mode, 50*time.Second, 10*time.Second, 50)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) negative score: %d", mode, s2)
		}
		s3 := CalculateScore(mode, 2*time.Second, 0, 10)
		if s3 < 0 {
			t.Fatalf("CalculateScore(%q) zero duration: %d", mode, s3)
		}
	}
}

func TestModelHardenR130OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"123.456", "−99.9", "0.0"},
		Tolerance:       math.NaN(),
	}

	if !IsOpenAnswerCorrect(qNum, "123.456") {
		t.Fatal("expected 123.456 to match")
	}
	if !IsOpenAnswerCorrect(qNum, "-99.9") {
		t.Fatal("expected -99.9 to match unicode minus")
	}
	if IsOpenAnswerCorrect(qNum, "124.0") {
		t.Fatal("expected 124.0 not to match")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*", "r130-test-wildcard"},
	}
	if !IsOpenAnswerCorrect(qText, "any-arbitrary-input-matched") {
		t.Fatal("expected wildcard '*' to match")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Fatal("expected empty answer to return false")
	}
}

func TestModelHardenR130ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 45
	iterations := 250

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"55.5", "−66.6"},
		Tolerance:       0.01,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 15*time.Second, w%8)
				_ = IsOpenAnswerCorrect(qNum, "55.51")
				_ = normalizeAnswerText("R130-Normalization Test #888 Café Au Lait œuf & § ±")
			}
		}(i)
	}
	wg.Wait()
}
