package sheets

import (
	"testing"
	"unicode"
)

func TestSanitizeSheetTextAndParseRowsHardening(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty", "", ""},
		{"plain", "  Hello World  ", "Hello World"},
		{"strips C0/C1 controls", "Quiz\x00\x07\x1b\x7f\u0085 Title", "Quiz Title"},
		{"strips bidi and zero-width", "\u202e\u2066Safe\u200b Text\u2069\ufeff\u00ad", "Safe Text"},
		{"preserves ZWJ emoji", "Family 👨\u200d👩\u200d👧 Quiz", "Family 👨\u200d👩\u200d👧 Quiz"},
		{"preserves ZWNJ", "می\u200cروم", "می\u200cروم"},
		{"drops invalid utf8 byte", "A\xffB", "AB"},
		{"strips unicode tags line separators word joiner", "Hi\u180e\u2028\u2029\u2060\u2061\u206f\U000e0001\U000e007f!", "Hi!"},
		{"format and control only becomes empty", "\x00\u200b\u202e\ufeff\u2060\U000e0001", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSheetText(tc.in)
			if got != tc.want {
				t.Fatalf("sanitizeSheetText(%q) = %q, want %q", tc.in, got, tc.want)
			}
			for _, r := range got {
				if (unicode.IsControl(r) && r != '\t' && r != '\n' && r != '\r') || isUnsafeFormatRune(r) {
					t.Fatalf("sanitizeSheetText(%q) leaked unsafe rune %U", tc.in, r)
				}
			}
		})
	}

	meta := [][]string{
		{"title", "default_time_sec", "scoring_mode"},
		{"\u202eMy\x00 Quiz\u200b", "20", "standard"},
	}
	questions := [][]string{
		{"type", "question", "option_a", "option_b", "correct_option", "correct_answer", "explanation", "image_alt"},
		{"mcq", "Prompt\x07\u202e?", "Red\u200b", "Blue\x1b", "A", "", "Because\u2066 yes\u2069", "Alt\x00 text\ufeff"},
		{"text", "Open\u200b?", "", "", "", "\u202eParis\x00|City\u200b of Light", "Note\x07", ""},
		{"mcq", "\u200b\u202e\x00", "A", "B", "A", "", "", ""}, // skipped because prompt empties out
	}

	spec, err := ParseRows("sanitize-test", meta, questions)
	if err != nil {
		t.Fatalf("ParseRows: %v", err)
	}
	if spec.Title != "My Quiz" {
		t.Fatalf("Title = %q, want %q", spec.Title, "My Quiz")
	}
	if len(spec.Questions) != 2 {
		t.Fatalf("Questions len = %d, want 2 (empty sanitized prompt row skipped)", len(spec.Questions))
	}
	q0 := spec.Questions[0]
	if q0.Prompt != "Prompt?" || q0.Options[0] != "Red" || q0.Options[1] != "Blue" || q0.Explanation != "Because yes" || q0.ImageAlt != "Alt text" {
		t.Fatalf("q0 not sanitized: %+v", q0)
	}
	q1 := spec.Questions[1]
	if q1.Prompt != "Open?" || q1.CorrectAnswer != "Paris" || len(q1.AcceptedAnswers) != 2 || q1.AcceptedAnswers[1] != "City of Light" || q1.Explanation != "Note" {
		t.Fatalf("q1 not sanitized: %+v", q1)
	}
	if _, err := ParseRows("empty-open-ans", meta, [][]string{
		{"type", "question", "correct_answer"},
		{"text", "Valid?", "\u200b\u202e\x00"},
	}); err == nil {
		t.Fatal("expected error when open question correct_answer becomes empty after sanitization")
	}

	for _, badURL := range []string{
		"https://example.com/a\u2028b.png",
		"https://example.com/a\u2060b.png",
		"https://example.com/a\U000e0001b.png",
	} {
		if err := validateHTTPSURL(badURL, true); err == nil {
			t.Fatalf("validateHTTPSURL(%q) should reject unsafe format runes", badURL)
		}
	}
}
