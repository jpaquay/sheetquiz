package game

import (
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestModelHardenR75CalculateScoreBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		mode      string
		elapsed   time.Duration
		duration  time.Duration
		newStreak int
		want      int
	}{
		{"speed_zero_elapsed_streak0", "speed", 0, 20 * time.Second, 0, 1000},
		{"speed_zero_elapsed_streak1", "speed", 0, 20 * time.Second, 1, 1000},
		{"speed_negative_elapsed_clamped", "speed", -5 * time.Second, 20 * time.Second, 1, 1000},
		{"speed_quarter_duration", "speed", 5 * time.Second, 20 * time.Second, 1, 875},
		{"speed_half_duration", "speed", 10 * time.Second, 20 * time.Second, 1, 750},
		{"speed_full_duration", "speed", 20 * time.Second, 20 * time.Second, 1, 500},
		{"speed_over_duration_clamped", "speed", 45 * time.Second, 20 * time.Second, 1, 500},
		{"speed_zero_duration_fallback", "speed", 10 * time.Second, 0, 1, 1000},
		{"speed_negative_duration_fallback", "speed", 10 * time.Second, -10 * time.Second, 1, 1000},
		{"speed_max_duration_zero_elapsed", "speed", 0, time.Duration(math.MaxInt64), 1, 1000},
		{"speed_max_duration_max_elapsed", "speed", time.Duration(math.MaxInt64), time.Duration(math.MaxInt64), 1, 500},
		{"speed_min_duration_fallback", "speed", 1 * time.Second, time.Duration(math.MinInt64), 2, 1100},
		{"speed_streak_2", "speed", 0, 20 * time.Second, 2, 1100},
		{"speed_streak_3", "speed", 0, 20 * time.Second, 3, 1200},
		{"speed_streak_4", "speed", 0, 20 * time.Second, 4, 1300},
		{"speed_streak_5", "speed", 0, 20 * time.Second, 5, 1400},
		{"speed_streak_6_cap", "speed", 0, 20 * time.Second, 6, 1500},
		{"speed_streak_10_cap", "speed", 0, 20 * time.Second, 10, 1500},
		{"speed_negative_streak", "speed", 10 * time.Second, 20 * time.Second, -3, 750},
		{"standard_ignores_elapsed", "standard", 20 * time.Second, 20 * time.Second, 1, 1000},
		{"standard_streak_6_cap", "standard", 99 * time.Second, 20 * time.Second, 6, 1500},
		{"empty_mode_defaults_1000", "", 20 * time.Second, 20 * time.Second, 3, 1200},
		{"uppercase_mode_treated_standard", "SPEED", 20 * time.Second, 20 * time.Second, 1, 1000},
		{"speed_rounding_midpoint", "speed", 1 * time.Second, 3 * time.Second, 1, 833},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CalculateScore(tc.mode, tc.elapsed, tc.duration, tc.newStreak); got != tc.want {
				t.Fatalf("CalculateScore(%q, %v, %v, %d) = %d, want %d", tc.mode, tc.elapsed, tc.duration, tc.newStreak, got, tc.want)
			}
		})
	}
}

func TestModelHardenR75IsOpenAnswerCorrectBoundaries(t *testing.T) {
	cases := []struct {
		name string
		q    sheets.QuestionSpec
		raw  string
		want bool
	}{
		{
			name: "empty_raw",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"alpha"}},
			raw:  "   \t\n  ",
			want: false,
		},
		{
			name: "empty_accepted_answers",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: nil},
			raw:  "alpha",
			want: false,
		},
		{
			name: "wildcard_matches_word",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{" * "}},
			raw:  "sample",
			want: true,
		},
		{
			name: "wildcard_rejects_punctuation_only",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}},
			raw:  "!!! --- ???",
			want: false,
		},
		{
			name: "wildcard_rejects_format_chars_only",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"*"}},
			raw:  "\u200b\u202e\ufeff",
			want: false,
		},
		{
			name: "text_nfd_combining_and_format_stripped",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"cafe"}},
			raw:  "CA\u200bFE\u0301",
			want: true,
		},
		{
			name: "text_ligatures_oe_ae_ss",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"oeuf aeon strasse"}},
			raw:  "œuf æon straße",
			want: true,
		},
		{
			name: "text_extended_accents_folded",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"acdeginorstuyz l"}},
			raw:  "ąčďęğįńøřśťůýż ł",
			want: true,
		},
		{
			name: "text_turkish_dotless_i_folded",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"istanbul"}},
			raw:  "ıstanbul",
			want: true,
		},
		{
			name: "text_punctuation_collapsed_to_single_space",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"alpha beta 42"}},
			raw:  "  Alpha, --  Beta!! (42)  ",
			want: true,
		},
		{
			name: "text_mismatch",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeText, AcceptedAnswers: []string{"alpha"}},
			raw:  "beta",
			want: false,
		},
		{
			name: "number_unicode_minus_both_sides",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"\u221212,5"}, Tolerance: 0},
			raw:  "\u221212.5",
			want: true,
		},
		{
			name: "number_tolerance_nan_clamped_zero",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.NaN()},
			raw:  "10.01",
			want: false,
		},
		{
			name: "number_tolerance_nan_exact_match",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.NaN()},
			raw:  "10",
			want: true,
		},
		{
			name: "number_tolerance_pos_inf_clamped_zero",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.Inf(1)},
			raw:  "11",
			want: false,
		},
		{
			name: "number_tolerance_neg_inf_clamped_zero",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: math.Inf(-1)},
			raw:  "10.5",
			want: false,
		},
		{
			name: "number_tolerance_negative_clamped_zero",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: -5},
			raw:  "10.1",
			want: false,
		},
		{
			name: "number_tolerance_boundary_inside",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: 0.25},
			raw:  "10.25",
			want: true,
		},
		{
			name: "number_tolerance_boundary_outside",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"10"}, Tolerance: 0.25},
			raw:  "10.2501",
			want: false,
		},
		{
			name: "number_skips_invalid_target_uses_later_valid",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"not-a-number", "1,234.5"}, Tolerance: 0},
			raw:  "1.234,5",
			want: true,
		},
		{
			name: "number_invalid_guess_rejected",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: []string{"42"}, Tolerance: 100},
			raw:  "forty-two",
			want: false,
		},
		{
			name: "number_empty_accepted_rejected",
			q:    sheets.QuestionSpec{Type: sheets.QuestionTypeNumber, AcceptedAnswers: nil, Tolerance: 100},
			raw:  "42",
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsOpenAnswerCorrect(tc.q, tc.raw); got != tc.want {
				t.Fatalf("IsOpenAnswerCorrect(%+v, %q) = %v, want %v", tc.q, tc.raw, got, tc.want)
			}
		})
	}
}

func TestModelHardenR75NormalizeAndFoldAccent(t *testing.T) {
	normCases := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"only_punctuation", "---...!!!", ""},
		{"only_combining_and_cf", "\u0301\u0308\u200b\u2060", ""},
		{"leading_trailing_mixed_sep", "  --alpha/beta:gamma--  ", "alpha beta gamma"},
		{"uppercase_ligatures_folded", "ŒUVRE ÆTHER", "oeuvre aether"},
		{"nfd_does_not_split_word", "re\u0301sume\u0301", "resume"},
		{"digits_preserved", "item-007/v2", "item 007 v2"},
	}
	for _, tc := range normCases {
		t.Run("norm_"+tc.name, func(t *testing.T) {
			if got := normalizeAnswerText(tc.in); got != tc.want {
				t.Fatalf("normalizeAnswerText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	foldCases := []struct {
		in   rune
		want rune
	}{
		{'à', 'a'}, {'å', 'a'}, {'ą', 'a'},
		{'ç', 'c'}, {'č', 'c'},
		{'ď', 'd'}, {'đ', 'd'},
		{'è', 'e'}, {'ě', 'e'},
		{'ğ', 'g'}, {'ģ', 'g'},
		{'ì', 'i'}, {'ı', 'i'},
		{'ł', 'l'},
		{'ñ', 'n'}, {'ň', 'n'},
		{'ò', 'o'}, {'ø', 'o'}, {'ő', 'o'},
		{'ŕ', 'r'}, {'ř', 'r'},
		{'ś', 's'}, {'š', 's'},
		{'ţ', 't'}, {'ŧ', 't'},
		{'ù', 'u'}, {'ů', 'u'}, {'ų', 'u'},
		{'ý', 'y'}, {'ŷ', 'y'},
		{'ź', 'z'}, {'ž', 'z'},
		{'x', 'x'}, {'9', '9'},
	}
	for _, tc := range foldCases {
		if got := foldAccent(tc.in); got != tc.want {
			t.Errorf("foldAccent(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestModelHardenR75ConcurrentRace(t *testing.T) {
	textQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeText,
		AcceptedAnswers: []string{"oeuf cafe", "alpha beta"},
	}
	numQ := sheets.QuestionSpec{
		Type:            sheets.QuestionTypeNumber,
		AcceptedAnswers: []string{"\u22121,234.5"},
		Tolerance:       0.5,
	}

	var wg sync.WaitGroup
	for g := range 24 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 32 {
				score := CalculateScore("speed", time.Duration(i)*time.Second, 30*time.Second, (id+i)%8)
				if score < 500 || score > 1500 {
					t.Errorf("CalculateScore out of bounds: %d", score)
				}
				if !IsOpenAnswerCorrect(textQ, "ŒUF\u200b cafe\u0301") {
					t.Errorf("expected text answer to match")
				}
				if !IsOpenAnswerCorrect(numQ, "-1234,8") {
					t.Errorf("expected numeric answer to match")
				}
				if got := normalizeAnswerText("  A\u0301" + strings.Repeat("!", i%4) + "B  "); got != "a b" && got != "ab" {
					t.Errorf("unexpected normalized value: %q", got)
				}
			}
		}(g)
	}
	wg.Wait()
}
