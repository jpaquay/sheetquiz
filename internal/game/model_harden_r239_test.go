package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR239Comprehensive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			modes := []string{"standard", "speed", "custom"}
			mode := modes[idx%len(modes)]
			score := CalculateScore(mode, time.Duration(idx+2)*time.Second, 40*time.Second, idx%7)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"239.0", "1000"},
				Tolerance:       0.02,
			}
			_ = IsOpenAnswerCorrect(qNum, "239.01")
			_ = IsOpenAnswerCorrect(qNum, "bad-number")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Round 239 Model Test", "R239 Solution"},
			}
			_ = IsOpenAnswerCorrect(qText, "   round   239   model   test   ")
			_ = IsOpenAnswerCorrect(qText, "R239 SOLUTION")

			norm := normalizeAnswerText("  R239--Model-Validation#Check!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
