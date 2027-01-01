package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR219Comprehensive(t *testing.T) {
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
			score := CalculateScore(mode, time.Duration(idx+2)*time.Second, 20*time.Second, idx%6)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"219.25", "500"},
				Tolerance:       0.05,
			}
			_ = IsOpenAnswerCorrect(qNum, "219.27")
			_ = IsOpenAnswerCorrect(qNum, "bad-number")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Model R219", "Harden R219 Answer"},
			}
			_ = IsOpenAnswerCorrect(qText, "   model   r219   ")
			_ = IsOpenAnswerCorrect(qText, "HARDEN R219 ANSWER")

			norm := normalizeAnswerText("  R219--Model  Validation!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
