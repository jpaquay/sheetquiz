package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR122ScoringAndOpenAnswerEdges(t *testing.T) {
	modes := []string{"speed", "standard", "custom", "unknown", ""}
	for _, mode := range modes {
		s1 := CalculateScore(mode, time.Second, 10*time.Second, 2)
		if s1 < 0 {
			t.Fatalf("CalculateScore(%q) negative score: %d", mode, s1)
		}
		s2 := CalculateScore(mode, -time.Second, 0, 100)
		if s2 < 0 {
			t.Fatalf("CalculateScore(%q) negative edge score: %d", mode, s2)
		}
	}

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"42.5", "100", "−15.2"},
		Tolerance:       0.05,
	}

	if !IsOpenAnswerCorrect(qNum, "42.52") {
		t.Fatal("expected 42.52 to match 42.5 within 0.05 tolerance")
	}
	if !IsOpenAnswerCorrect(qNum, "-15.22") {
		t.Fatal("expected -15.22 to match unicode minus −15.2 within tolerance")
	}
	if IsOpenAnswerCorrect(qNum, "invalid-num") {
		t.Fatal("expected non-numeric answer for number question to return false")
	}

	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r122-target_test", "café au lait"},
	}
	if !IsOpenAnswerCorrect(qText, "R122-TARGET_TEST") {
		t.Fatal("expected case-insensitive match for text question")
	}
	if !IsOpenAnswerCorrect(qText, "cafe au lait") {
		t.Fatal("expected accent-folded match for text question")
	}
	if IsOpenAnswerCorrect(qText, "") {
		t.Fatal("expected empty answer to return false")
	}
}

func TestModelHardenR122ConcurrentStress(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
	iterations := 250

	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"123.45"},
		Tolerance:       0.01,
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, 5*time.Second, w%20)
				_ = IsOpenAnswerCorrect(qNum, "123.455")
				_ = normalizeAnswerText("R122-Model Normalization Test #999 Café Au Lait")
			}
		}(i)
	}
	wg.Wait()
}
