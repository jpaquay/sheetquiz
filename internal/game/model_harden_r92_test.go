package game

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR92ScoringEdgeCases(t *testing.T) {
	modes := []string{"speed", "standard"}
	for _, mode := range modes {
		s1 := CalculateScore(mode, -time.Second, 10*time.Second, 0)
		if s1 <= 0 {
			t.Fatalf("CalculateScore(%q, negative elapsed) = %d, expected > 0", mode, s1)
		}

		s2 := CalculateScore(mode, time.Second, 0, 10)
		if s2 <= 0 {
			t.Fatalf("CalculateScore(%q, zero duration) = %d, expected > 0", mode, s2)
		}
	}

	// Standard mode with massive streak guarantees 1000 + 500 = 1500
	sStandard := CalculateScore("standard", 0, 0, 100)
	if sStandard < 1500 {
		t.Fatalf("CalculateScore(standard, massive streak) = %d, expected >= 1500", sStandard)
	}
}

func TestModelHardenR92OpenAnswerAndToleranceEdges(t *testing.T) {
	qNumNaN := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42"},
		Tolerance:       math.NaN(),
	}
	if !IsOpenAnswerCorrect(qNumNaN, "42") {
		t.Fatal("NaN tolerance should be handled as 0 tolerance")
	}
	if IsOpenAnswerCorrect(qNumNaN, "43") {
		t.Fatal("43 should not match 42 with NaN tolerance")
	}

	// Inf tolerance is clamped to 0 by IsOpenAnswerCorrect for safety
	qNumInf := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42"},
		Tolerance:       math.Inf(1),
	}
	if IsOpenAnswerCorrect(qNumInf, "99999") {
		t.Fatal("Inf tolerance should be clamped to 0, so 99999 should not match 42")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"façade", "œsophage", "groß"},
	}

	if !IsOpenAnswerCorrect(qText, "  FACADE  ") {
		t.Fatal("normalized facade should match façade")
	}
	if !IsOpenAnswerCorrect(qText, "oesophage") {
		t.Fatal("oesophage should match œsophage")
	}
	if !IsOpenAnswerCorrect(qText, "gross") {
		t.Fatal("gross should match groß")
	}
}

func TestModelHardenR92ConcurrentModelRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 25
	iterations := 50

	q := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100", "200"},
		Tolerance:       2.5,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 10*time.Second, workerID%8)
				_ = IsOpenAnswerCorrect(q, "101.5")
				_ = normalizeAnswerText("Test Café String #123")
			}
		}(i)
	}
	wg.Wait()
}
