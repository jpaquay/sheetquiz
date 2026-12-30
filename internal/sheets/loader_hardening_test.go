package sheets

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIndexHeadersBOMAndInvisibleRunesWithDuplicates(t *testing.T) {
	headers := indexHeaders([]string{
		"\ufeff\ufeff question ",
		"\u200bQUESTION",
		"\u202e option_a",
		"option_b\ufeff",
		"\x00correct_option\u200b",
		"\ufeff\u200b",
	})

	want := map[string]int{
		"question":       0,
		"option_a":       2,
		"option_b":       3,
		"correct_option": 4,
	}
	if len(headers) != len(want) {
		t.Fatalf("headers len = %d, want %d (%v)", len(headers), len(want), headers)
	}
	for k, idx := range want {
		if got, ok := headers[k]; !ok || got != idx {
			t.Fatalf("headers[%q] = (%d, %v), want (%d, true)", k, got, ok, idx)
		}
	}

	spec, err := ParseRows("bom-dup", nil, [][]string{
		{"\ufeff question", "option_a", "option_b", "correct_option", "\u200bquestion"},
		{"First wins?", "Yes", "No", "A", "Duplicate ignored"},
	})
	if err != nil {
		t.Fatalf("ParseRows: %v", err)
	}
	if got := spec.Questions[0].Prompt; got != "First wins?" {
		t.Fatalf("Prompt = %q, want %q", got, "First wins?")
	}
}

func TestParseRowsSanitizedCorrectOptionAndTODO(t *testing.T) {
	spec, err := ParseRows("sanitized-opts", nil, [][]string{
		{"type", "question", "option_a", "option_b", "correct_option"},
		{"mcq", "Q1?", "Red", "Blue", "\ufeff\u200bB\u202e"},
	})
	if err != nil {
		t.Fatalf("expected sanitized correct_option to resolve, got %v", err)
	}
	if spec.Questions[0].CorrectIndex != 1 {
		t.Fatalf("CorrectIndex = %d, want 1", spec.Questions[0].CorrectIndex)
	}

	for _, badAns := range []string{"\u200bTODO", "\ufeff todo later", "\u202eTODO: fill"} {
		_, err := ParseRows("todo-bypass", nil, [][]string{
			{"type", "question", "correct_answer"},
			{"text", "Open?", badAns},
		})
		if err == nil {
			t.Fatalf("expected %q to be rejected as missing/TODO answer", badAns)
		}
	}
}

func TestParseRowsOversizedCellBoundsAndErrTruncation(t *testing.T) {
	huge := strings.Repeat("x", 4096)

	if _, err := ParseFlexibleFloat(strings.Repeat("1", maxFloatInputBytes+1)); err == nil {
		t.Fatal("expected oversized float string to fail")
	}

	// Many empty delimiters must not fail or blow up memory.
	manyPipes := strings.Repeat("|", 5000) + "42" + strings.Repeat("|", 5000)
	spec, err := ParseRows("many-pipes", nil, [][]string{
		{"type", "question", "correct_answer", "tolerance"},
		{"number", "Answer?", manyPipes, "-0.0"},
	})
	if err != nil {
		t.Fatalf("many empty alias delimiters failed: %v", err)
	}
	if len(spec.Questions[0].AcceptedAnswers) != 1 || spec.Questions[0].AcceptedAnswers[0] != "42" {
		t.Fatalf("AcceptedAnswers = %v, want [42]", spec.Questions[0].AcceptedAnswers)
	}
	if math.Signbit(spec.Questions[0].Tolerance) || spec.Questions[0].Tolerance != 0 {
		t.Fatalf("expected normalized +0 tolerance, got %g (signbit=%v)", spec.Questions[0].Tolerance, math.Signbit(spec.Questions[0].Tolerance))
	}

	// Oversized invalid values must produce bounded error strings.
	errCases := []struct {
		name string
		meta [][]string
		qs   [][]string
	}{
		{
			name: "meta lang",
			meta: [][]string{{"lang"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "meta default_time_sec",
			meta: [][]string{{"default_time_sec"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "meta scoring_mode",
			meta: [][]string{{"scoring_mode"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "question type",
			qs:   [][]string{{"type", "question", "correct_answer"}, {huge, "Q?", "A"}},
		},
		{
			name: "question time_sec",
			qs:   [][]string{{"time_sec", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question points_multiplier",
			qs:   [][]string{{"points_multiplier", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question practice",
			qs:   [][]string{{"practice", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question correct_option",
			qs:   [][]string{{"type", "question", "option_a", "option_b", "correct_option"}, {"mcq", "Q?", "A", "B", huge}},
		},
		{
			name: "number correct_answer",
			qs:   [][]string{{"type", "question", "correct_answer"}, {"number", "Q?", strings.Repeat("a", MaxAnswerRunes)}},
		},
		{
			name: "number tolerance",
			qs:   [][]string{{"type", "question", "correct_answer", "tolerance"}, {"number", "Q?", "5", huge}},
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRows("trunc-"+tc.name, tc.meta, tc.qs)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if utf8.RuneCountInString(err.Error()) > 220 {
				t.Fatalf("error message not bounded (%d runes): %q", utf8.RuneCountInString(err.Error()), err.Error())
			}
			if !strings.Contains(err.Error(), "…") {
				t.Fatalf("expected truncated error ellipsis, got %q", err.Error())
			}
		})
	}

	// validateHTTPSURL rejects unsafe Unicode format runes.
	for _, badURL := range []string{
		"https://example.com/\u200bpath",
		"https://example.com/\u202eexe",
		"https://example.com/\ufeffimg.png",
	} {
		if err := validateHTTPSURL(badURL, true); err == nil {
			t.Fatalf("expected URL with unsafe format rune to be rejected: %q", badURL)
		}
	}
}

func TestFetchTabCSVBytesDetectsBOMPrefixedHTMLAuthGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("\xef\xbb\xbf   <!DOCTYPE html><html><body>Sign in</body></html>"))
	}))
	defer srv.Close()

	_, err := fetchTabCSVBytes(context.Background(), srv.Client(), srv.URL, "sheet-id", "Meta")
	if err != ErrPublicSheetAuthGate {
		t.Fatalf("expected ErrPublicSheetAuthGate for BOM-prefixed HTML, got %v", err)
	}
}
