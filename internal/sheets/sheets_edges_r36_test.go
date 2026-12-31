package sheets

import (
	"strings"
	"testing"
)

func TestSheetsEdgesR36ParsingAndSanitizationEdges(t *testing.T) {
	t.Run("normalize_quiz_lang_variants", func(t *testing.T) {
		tests := []struct {
			input   string
			want    string
			wantErr bool
		}{
			{"  fr-FR  ", "fr", false},
			{"ENGLISH", "en", false},
			{"français", "fr", false},
			{"invalid_lang", "", true},
		}
		for _, tc := range tests {
			got, err := NormalizeQuizLang(tc.input)
			if (err != nil) != tc.wantErr {
				t.Errorf("NormalizeQuizLang(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
			}
		}
	})

	t.Run("parse_practice_flag_variants", func(t *testing.T) {
		tests := []struct {
			input   string
			want    bool
			wantErr bool
		}{
			{"yes", true, false},
			{"OUI", true, false},
			{"1", true, false},
			{"false", false, false},
			{"non", false, false},
			{"badval", false, true},
		}
		for _, tc := range tests {
			got, err := parsePracticeFlag(tc.input)
			if (err != nil) != tc.wantErr {
				t.Errorf("parsePracticeFlag(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
			}
		}
	})

	t.Run("extract_sheet_id_complex_urls", func(t *testing.T) {
		validID := strings.Repeat("A", 25)
		urlStr := "https://docs.google.com/spreadsheets/u/1/d/" + validID + "/edit#gid=0"
		id, err := ExtractSheetID(urlStr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != validID {
			t.Errorf("expected %q, got %q", validID, id)
		}

		// Invalid host
		if _, err := ExtractSheetID("https://evil.com/spreadsheets/d/" + validID); err == nil {
			t.Error("expected error for disallowed host")
		}

		// Control rune check on raw ID
		if _, err := ExtractSheetID(validID[:10] + "\n" + validID[10:] + "123"); err == nil {
			t.Error("expected error for control rune")
		}
	})

	t.Run("sanitize_sheet_text_repeat", func(t *testing.T) {
		longStr := "What is " + strings.Repeat("math ", 20) + "?"
		sanitized := sanitizeSheetText(longStr)
		if len(sanitized) == 0 {
			t.Error("expected non-empty sanitized string")
		}

		explanation := sanitizeSheetText(strings.Repeat("Because ", 150))
		if explanation == "" {
			t.Error("expected explanation")
		}
	})

	t.Run("demo_quiz_validity", func(t *testing.T) {
		dq := DemoQuiz()
		if dq == nil || len(dq.Questions) == 0 {
			t.Error("expected valid demo quiz")
		}
	})
}
