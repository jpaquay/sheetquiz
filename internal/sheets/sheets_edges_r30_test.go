package sheets

import (
	"strings"
	"testing"
)

func TestSheetsEdgesR30LoaderAndSanitize(t *testing.T) {
	t.Run("sheet_id_extraction_repeat_edges", func(t *testing.T) {
		baseID := strings.Repeat("A", 12) + "-" + strings.Repeat("x", 10)
		urlStr := "https://docs.google.com/spreadsheets/d/" + baseID + "/edit#gid=123"
		id, err := ExtractSheetID(urlStr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if id != baseID {
			t.Errorf("expected %q, got %q", baseID, id)
		}
	})

	t.Run("quiz_lang_normalization_repeat", func(t *testing.T) {
		langInput := strings.Repeat("en", 1)
		lang, err := NormalizeQuizLang(langInput)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lang != "en" {
			t.Errorf("expected 'en', got %q", lang)
		}
	})

	t.Run("flexible_float_repeat_parsing", func(t *testing.T) {
		numStr := strings.Repeat("9", 3) + "." + strings.Repeat("9", 2)
		val, err := ParseFlexibleFloat(numStr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if val != 999.99 {
			t.Errorf("expected 999.99, got %v", val)
		}
	})
}
