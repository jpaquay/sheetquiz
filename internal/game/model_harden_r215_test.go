package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR215Comprehensive(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mode := "standard"
			if idx%3 == 1 {
				mode = "speed"
			} else if idx%3 == 2 {
				mode = "custom"
			}
			score := CalculateScore(mode, time.Duration(idx+1)*time.Second, 15*time.Second, idx%5)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"215.75", "1000"},
				Tolerance:       0.02,
			}
			_ = IsOpenAnswerCorrect(qNum, "215.76")
			_ = IsOpenAnswerCorrect(qNum, "invalid")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Model R215", "R215 Test Answer"},
			}
			_ = IsOpenAnswerCorrect(qText, "   model   r215   ")
			_ = IsOpenAnswerCorrect(qText, "R215 TEST ANSWER")

			norm := normalizeAnswerText("  R215--Test  String!  ")
			if norm == "" {
				t.Error("expected non-empty normalized text")
			}
		}(i)
	}
	wg.Wait()
}
