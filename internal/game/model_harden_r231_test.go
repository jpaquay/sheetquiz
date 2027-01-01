package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR231Comprehensive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 35; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			modes := []string{"standard", "speed", "custom"}
			mode := modes[idx%len(modes)]
			score := CalculateScore(mode, time.Duration(idx+2)*time.Second, 25*time.Second, idx%7)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"231.5", "1000"},
				Tolerance:       0.02,
			}
			_ = IsOpenAnswerCorrect(qNum, "231.52")
			_ = IsOpenAnswerCorrect(qNum, "bad-number")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Round 231 Model", "R231 Answer"},
			}
			_ = IsOpenAnswerCorrect(qText, "   round   231   model   ")
			_ = IsOpenAnswerCorrect(qText, "R231 ANSWER")

			norm := normalizeAnswerText("  R231--Model-Test#Validation!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
