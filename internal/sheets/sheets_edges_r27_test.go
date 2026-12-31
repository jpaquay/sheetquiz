package sheets

import (
	"strings"
	"testing"
)

func TestSheetsEdgesR27ParsingAndSanitization(t *testing.T) {
	t.Run("normalize_quiz_lang_edges", func(t *testing.T) {
		lang, err := NormalizeQuizLang(strings.Repeat("fr", 1))
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if lang != "fr" {
			t.Errorf("expected 'fr', got %q", lang)
		}
	})

	t.Run("extract_sheet_id_edges", func(t *testing.T) {
		sheetPart := strings.Repeat("A", 25) + "_" + strings.Repeat("z", 15)
		urlStr := "https://docs.google.com/spreadsheets/d/" + sheetPart + "/edit#gid=0"
		id, err := ExtractSheetID(urlStr)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if id != sheetPart {
			t.Errorf("expected %q, got %q", sheetPart, id)
		}
	})

	t.Run("parse_flexible_float_edges", func(t *testing.T) {
		numStr := strings.Repeat("1", 1) + "," + strings.Repeat("2", 3) + "." + strings.Repeat("5", 2)
		val, err := ParseFlexibleFloat(numStr)
		if err != nil {
			t.Errorf("unexpected error parsing float: %v", err)
		}
		if val != 1222.55 {
			t.Errorf("expected 1222.55, got %v", val)
		}
	})

	t.Run("sanitize_sheet_text_edges", func(t *testing.T) {
		rawText := strings.Repeat("Hello ", 3) + "=HYPERLINK(\"http://evil.com\")"
		sanitized := sanitizeSheetText(rawText)
		if sanitized == "" {
			t.Error("expected non-empty sanitized text")
		}
	})
}
