package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR110ScoringEdges(t *testing.T) {
	modes := []string{"speed", "standard", "custom", ""}
	for _, mode := range modes {
		s1 := CalculateScore(mode, -time.Second, 5*time.Second, 0)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative score: %d", mode, s1)
		}
		s2 := CalculateScore(mode, 10*time.Second, 5*time.Second, 10)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) high streak score negative: %d", mode, s2)
		}
		s3 := CalculateScore(mode, 0, 0, 7)
		if s3 < 1000 {
			t.Fatalf("CalculateScore zero duration base score check failed: %d", s3)
		}
	}
}

func TestModelHardenR110OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42", "3.14159"},
		Tolerance:       0.05,
	}

	if !IsOpenAnswerCorrect(qNum, "41.98") {
		t.Fatal("expected 41.98 to match 42 within 0.05 tolerance")
	}
	if IsOpenAnswerCorrect(qNum, "not-a-number") {
		t.Fatal("expected invalid number parse to return false")
	}
	if IsOpenAnswerCorrect(qNum, "") {
		t.Fatal("expected empty answer to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*", "Sample-Target_123"},
	}
	if !IsOpenAnswerCorrect(qText, "any-arbitrary-input") {
		t.Fatal("expected wildcard '*' accepted answer to match")
	}

	qWildcard := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"*"},
	}
	if !IsOpenAnswerCorrect(qWildcard, "hello world") {
		t.Fatal("expected wildcard to match any non-empty input")
	}
	if IsOpenAnswerCorrect(qWildcard, "   ") {
		t.Fatal("expected whitespace-only input to return false for wildcard")
	}
}

func TestModelHardenR110ConcurrentModelStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 24
	iterations := 100

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.0", "200.0"},
		Tolerance:       0.5,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 5*time.Second, worker)
				_ = CalculateScore("standard", time.Duration(j)*time.Millisecond, 5*time.Second, worker)
				_ = IsOpenAnswerCorrect(qNum, "100.2")
				_ = normalizeAnswerText("Test-Normalization_String-#123 Cafe au Lait")
			}
		}(i)
	}
	wg.Wait()
}
