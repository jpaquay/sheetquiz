package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR104ScoringAndToleranceEdges(t *testing.T) {
	modes := []string{"speed", "standard", "unknown"}
	for _, mode := range modes {
		s1 := CalculateScore(mode, 0, 10*time.Second, 100)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative score: %d", mode, s1)
		}

		s2 := CalculateScore(mode, 15*time.Second, 10*time.Second, -5)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) negative score with negative streak: %d", mode, s2)
		}
	}

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"3.14159", "42"},
		Tolerance:       0.01,
	}

	if !IsOpenAnswerCorrect(qNum, "3.142") {
		t.Fatal("3.142 should be within 0.01 tolerance of 3.14159")
	}
	if IsOpenAnswerCorrect(qNum, "3.16") {
		t.Fatal("3.16 should exceed 0.01 tolerance of 3.14159")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Test-Answer_123", "Café au Lait"},
	}

	if !IsOpenAnswerCorrect(qText, "  test-answer_123  ") {
		t.Fatal("normalized text should match")
	}
	if !IsOpenAnswerCorrect(qText, "cafe au lait") {
		t.Fatal("cafe au lait should match Café au Lait")
	}
}

func TestModelHardenR104ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 30
	iterations := 100

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.5", "200"},
		Tolerance:       1.0,
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"Sample Answer"},
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 5*time.Second, workerID)
				_ = CalculateScore("standard", time.Duration(j)*time.Millisecond, 5*time.Second, workerID)
				_ = IsOpenAnswerCorrect(qNum, "101.0")
				_ = IsOpenAnswerCorrect(qText, "sample answer")
				_ = normalizeAnswerText("Concurrent String Processing Test #ABC-123")
			}
		}(i)
	}
	wg.Wait()
}
