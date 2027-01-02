package game

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR244CalculateScoreSpeedRoundingAndBounds(t *testing.T) {
	cases := []struct {
		name     string
		mode     string
		elapsed  time.Duration
		duration time.Duration
		streak   int
		want     int
	}{
		{name: "standard ignores elapsed", mode: "standard", elapsed: 99 * time.Second, duration: 10 * time.Second, streak: 1, want: 1000},
		{name: "empty mode defaults standard", mode: "", elapsed: 10 * time.Second, duration: 10 * time.Second, streak: 0, want: 1000},
		{name: "unknown mode defaults standard", mode: "other", elapsed: 5 * time.Second, duration: 10 * time.Second, streak: -3, want: 1000},
		{name: "speed zero duration", mode: "speed", elapsed: 5 * time.Second, duration: 0, streak: 1, want: 1000},
		{name: "speed negative duration", mode: "speed", elapsed: 5 * time.Second, duration: -1 * time.Second, streak: 2, want: 1100},
		{name: "speed negative elapsed clamped", mode: "speed", elapsed: -2 * time.Second, duration: 10 * time.Second, streak: 1, want: 1000},
		{name: "speed zero elapsed", mode: "speed", elapsed: 0, duration: 10 * time.Second, streak: 1, want: 1000},
		{name: "speed half duration", mode: "speed", elapsed: 5 * time.Second, duration: 10 * time.Second, streak: 3, want: 950},
		{name: "speed full duration", mode: "speed", elapsed: 10 * time.Second, duration: 10 * time.Second, streak: 4, want: 800},
		{name: "speed over duration clamped", mode: "speed", elapsed: 100 * time.Second, duration: 10 * time.Second, streak: 5, want: 900},
		{name: "streak 6 cap", mode: "standard", elapsed: 0, duration: 10 * time.Second, streak: 6, want: 1500},
		{name: "streak 100 cap", mode: "standard", elapsed: 0, duration: 10 * time.Second, streak: 100, want: 1500},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.streak); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

func TestModelHardenR244NumberToleranceAndUnicodeMinusEdges(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"not-a-number", "\u221212.5"},
		Tolerance:       0.25,
	}

	if !IsOpenAnswerCorrect(qNum, "-12.5") {
		t.Fatal("expected ASCII minus to match unicode minus target")
	}
	if !IsOpenAnswerCorrect(qNum, " \u221212.75 ") {
		t.Fatal("expected unicode minus input at exact tolerance boundary")
	}
	if !IsOpenAnswerCorrect(qNum, "-12.7500000001") {
		t.Fatal("expected value within 1e-9 epsilon to be accepted")
	}
	if IsOpenAnswerCorrect(qNum, "-12.750001") {
		t.Fatal("expected value outside tolerance+epsilon to be rejected")
	}
	if IsOpenAnswerCorrect(qNum, "   ") || IsOpenAnswerCorrect(qNum, "abc") {
		t.Fatal("expected blank/non-numeric input to be rejected")
	}

	for _, badTol := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -5} {
		q := sheets.QuestionSpec{
			Type:            sheets.QuestionTypeNumber,
			AcceptedAnswers: []string{"42"},
			Tolerance:       badTol,
		}
		if !IsOpenAnswerCorrect(q, "42") {
			t.Fatalf("expected exact match with bad tolerance %v", badTol)
		}
		if IsOpenAnswerCorrect(q, "42.01") {
			t.Fatalf("expected non-exact match rejected when bad tolerance %v clamps to 0", badTol)
		}
	}
}

func TestModelHardenR244TextNormalizationWildcardAndFullAccentFamilies(t *testing.T) {
	wildcard := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{" * "},
	}
	if !IsOpenAnswerCorrect(wildcard, "any valid value") {
		t.Fatal("expected wildcard to accept normalized non-empty answer")
	}
	if IsOpenAnswerCorrect(wildcard, "  \u200b\u200c\ufeff\u202e!!!---  ") {
		t.Fatal("expected wildcard to reject format/punctuation-only answer")
	}

	emptySpec := sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: nil}
	if IsOpenAnswerCorrect(emptySpec, "answer") {
		t.Fatal("expected false when AcceptedAnswers is empty")
	}

	normCases := []struct {
		in   string
		want string
	}{
		{"  Cafe\u0301  ", "cafe"},
		{"\u200bCo\u200coperate\ufeff", "cooperate"},
		{"Œuvre Ægis Straße ẞ", "oeuvre aegis strasse ss"},
		{"àáâäãåāăą", "aaaaaaaaa"},
		{"çćĉċč ďđ èéêëēĕėęě", "ccccc dd eeeeeeeee"},
		{"ğĝġģ ìíîïĩīĭįı ł", "gggg iiiiiiiii l"},
		{"ñńņň òóôöõøōŏő ŕŗř", "nnnn ooooooooo rrr"},
		{"śŝşš ţťŧ ùúûüũūŭůűų", "ssss ttt uuuuuuuuuu"},
		{"ýÿŷ źżž", "yyy zzz"},
		{"  alpha--beta__gamma!!  ", "alpha beta gamma"},
	}

	for _, tc := range normCases {
		if got := normalizeAnswerText(tc.in); got != tc.want {
			t.Errorf("normalizeAnswerText(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Empty-type question falls through to text matching.
	qDefault := sheets.QuestionSpec{
		AcceptedAnswers: []string{"œuvre d'art"},
	}
	if !IsOpenAnswerCorrect(qDefault, "OEUVRE D\u2019ART") {
		t.Fatal("expected ligature and smart-apostrophe normalization match")
	}
}

func TestModelHardenR244ConcurrentModelEvaluationRace(t *testing.T) {
	qNum := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"\u221210.5", "244"},
		Tolerance:       0.1,
	}
	qText := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"r244 cafe\u0301", "straße"},
	}

	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 20 {
				if got := CalculateScore("speed", 5*time.Second, 10*time.Second, (idx+j)%6+1); got < 750 || got > 1250 {
					t.Errorf("unexpected speed score: %d", got)
				}
				if !IsOpenAnswerCorrect(qNum, "-10.55") {
					t.Error("expected concurrent numeric match")
				}
				if IsOpenAnswerCorrect(qNum, "-10.9") {
					t.Error("expected concurrent numeric mismatch")
				}
				if !IsOpenAnswerCorrect(qText, "R244\u200b CAFE!") {
					t.Error("expected concurrent NFD+Cf text match")
				}
				if got := foldAccent('ø'); got != 'o' {
					t.Errorf("expected foldAccent('ø')='o', got %q", got)
				}
			}
		}(i)
	}
	wg.Wait()
}
