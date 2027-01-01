package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR235Comprehensive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			modes := []string{"standard", "speed", "custom"}
			mode := modes[idx%len(modes)]
			score := CalculateScore(mode, time.Duration(idx+3)*time.Second, 30*time.Second, idx%6)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"235.0", "999"},
				Tolerance:       0.01,
			}
			_ = IsOpenAnswerCorrect(qNum, "235.01")
			_ = IsOpenAnswerCorrect(qNum, "invalid-val")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Round 235 Model", "R235 Answer"},
			}
			_ = IsOpenAnswerCorrect(qText, "   round   235   model   ")
			_ = IsOpenAnswerCorrect(qText, "R235 ANSWER")

			norm := normalizeAnswerText("  R235--Model-Test#Validation!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
