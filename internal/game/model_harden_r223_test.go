package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR223Comprehensive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mode := "standard"
			if idx%3 == 1 {
				mode = "speed"
			} else if idx%3 == 2 {
				mode = "custom"
			}
			score := CalculateScore(mode, time.Duration(idx+1)*time.Second, 20*time.Second, idx%6)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"223.5", "500"},
				Tolerance:       0.01,
			}
			_ = IsOpenAnswerCorrect(qNum, "223.51")
			_ = IsOpenAnswerCorrect(qNum, "invalid-num")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Model R223", "R223 Answer Text"},
			}
			_ = IsOpenAnswerCorrect(qText, "   model   r223   ")
			_ = IsOpenAnswerCorrect(qText, "R223 ANSWER TEXT")

			norm := normalizeAnswerText("  R223--Model  Validation!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
