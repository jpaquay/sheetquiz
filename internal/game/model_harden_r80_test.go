package game

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR80CalculateScoreEdgeCases(t *testing.T) {
	testCases := []struct {
		name      string
		mode      string
		elapsed   time.Duration
		duration  time.Duration
		newStreak int
		wantMin   int
		wantMax   int
	}{
		{"extreme_negative_elapsed", "speed", -time.Hour, time.Minute, 0, 1000, 1000},
		{"extreme_large_elapsed", "speed", time.Hour, time.Minute, 0, 500, 500},
		{"zero_duration_speed", "speed", time.Second, 0, 0, 1000, 1000},
		{"negative_duration_speed", "speed", time.Second, -time.Second, 0, 1000, 1000},
		{"massive_streak", "standard", 0, 0, 100, 1500, 1500},
		{"zero_streak", "standard", 0, 0, 0, 1000, 1000},
		{"unknown_scoring_mode", "custom_mode", 5 * time.Second, 10 * time.Second, 3, 1200, 1200},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.newStreak)
			if got < tc.wantMin || got > tc.wantMax {
				t.Fatalf("CalculateScore(%q, %v, %v, %d) = %d, want between %d and %d",
					tc.mode, tc.elapsed, tc.duration, tc.newStreak, got, tc.wantMin, tc.wantMax)
			}
		})
	}
}

func TestModelHardenR80IsOpenAnswerCorrectAndNormalizeEdgeCases(t *testing.T) {
	q := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"test answer", "*", "alpha"},
	}

	if !IsOpenAnswerCorrect(q, "  TEST  ANSWER  ") {
		t.Fatal("normalized text answer should match")
	}

	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"100.5", "invalid_num"},
		Tolerance:       -10,
	}
	if !IsOpenAnswerCorrect(numQ, "100.5") {
		t.Fatal("exact number match with negative tolerance clamped to 0 should succeed")
	}
	if IsOpenAnswerCorrect(numQ, "101.0") {
		t.Fatal("number outside tolerance should fail")
	}

	runes := []rune{'à', 'é', 'î', 'ö', 'ü', 'ÿ', 'ç', 'ñ', 'ř', 'ž', 'Æ', 'Œ', 'ß'}
	for _, r := range runes {
		_ = foldAccent(r)
	}

	complexStr := "  Café  \u200b\u2028  Rësume\u0301  \t 123-456  "
	gotNorm := normalizeAnswerText(complexStr)
	if !strings.Contains(gotNorm, "cafe") && !strings.Contains(gotNorm, "resume") {
		t.Fatalf("unexpected normalized text: %q", gotNorm)
	}
}

func TestModelHardenR80ConcurrentModelRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			q := sheets.QuestionSpec{
				Type:            sheets.QuestionTypeNumber,
				AcceptedAnswers: []string{"42", "100"},
				Tolerance:       1.5,
			}
			for j := 0; j < 100; j++ {
				_ = CalculateScore("speed", time.Duration(j)*time.Millisecond, time.Second, (worker+j)%8)
				_ = IsOpenAnswerCorrect(q, "41.8")
				_ = normalizeAnswerText(fmt.Sprintf("Test Case #%d-%d", worker, j))
				_ = foldAccent('ä')
			}
		}(i)
	}
	wg.Wait()
}
