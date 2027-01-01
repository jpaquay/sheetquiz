package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR118ScoringEdges(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", ""}
	for _, mode := range modes {
		// Zero elapsed
		s1 := CalculateScore(mode, 0, 10*time.Second, 1)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) zero elapsed score negative: %d", mode, s1)
		}
		// Duration zero
		s2 := CalculateScore(mode, time.Second, 0, 5)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) zero duration score negative: %d", mode, s2)
		}
		// Large streak and negative elapsed
		s3 := CalculateScore(mode, -2*time.Second, 5*time.Second, 50)
		if s3 < 0 {
			t.Fatalf("CalculateScore(%q) negative elapsed/large streak score: %d", mode, s3)
		}
	}
}

func TestModelHardenR118OpenAnswerEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"10.5", "20", "−30.2"},
		Tolerance:       0.2,
	}

	if !IsOpenAnswerCorrect(qNum, "10.65") {
		t.Fatal("expected 10.65 to match 10.5 within 0.2 tolerance")
	}
	if !IsOpenAnswerCorrect(qNum, "-30.3") {
		t.Fatal("expected -30.3 to match unicode minus −30.2 within 0.2 tolerance")
	}
	if IsOpenAnswerCorrect(qNum, "abc") {
		t.Fatal("expected alphabetical input for number question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"test-target_123", "café au lait"},
	}
	if !IsOpenAnswerCorrect(qText, "TEST-TARGET_123") {
		t.Fatal("expected case-insensitive match for text question")
	}
	if !IsOpenAnswerCorrect(qText, "cafe au lait") {
		t.Fatal("expected accent-folded match for text question")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Fatal("expected empty answer string to return false")
	}
}

func TestModelHardenR118ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
	iterations := 200

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"99.9"},
		Tolerance:       0.1,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 10*time.Second, w%15)
				_ = IsOpenAnswerCorrect(qNum, "99.95")
				_ = normalizeAnswerText("R118-Model_Normalization Test #123 Café Au Lait")
			}
		}(i)
	}
	wg.Wait()
}
