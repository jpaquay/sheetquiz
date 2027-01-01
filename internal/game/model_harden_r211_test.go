package game

import (
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR211Comprehensive(t *testing.T) {
	// Concurrent score calculation and open answer checking under race detector
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mode := "standard"
			if idx%2 == 1 {
				mode = "speed"
			}
			score := CalculateScore(mode, time.Duration(idx+1)*time.Second, 10*time.Second, 10)
			if score < 0 {
				t.Errorf("unexpected negative score: %d", score)
			}

			qNum := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"211.5", "100"},
				Tolerance:       0.01,
			}
			_ = IsOpenAnswerCorrect(qNum, "211.51")

			qText := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeText,
				AcceptedAnswers: []string{"Question R211", "Test Answer"},
			}
			_ = IsOpenAnswerCorrect(qText, "   question   r211   ")
		}(i)
	}
	wg.Wait()
}
