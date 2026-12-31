package sheets

import (
	"strings"
	"testing"
)

func TestSheetsEdgesR25LoaderAndSanitize(t *testing.T) {
	t.Run("normalize_quiz_lang_edges", func(t *testing.T) {
		lang, err := NormalizeQuizLang(strings.Repeat("en", 1))
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if lang != "en" {
			t.Errorf("expected 'en', got %q", lang)
		}

		_, err = NormalizeQuizLang(strings.Repeat("x", 20))
		if err == nil {
			t.Error("expected error for overly long language specifier")
		}
	})

	t.Run("parse_practice_flag_edges", func(t *testing.T) {
		b, err := parsePracticeFlag("true")
		if err != nil || !b {
			t.Errorf("expected true, got %v, err %v", b, err)
		}

		b2, err := parsePracticeFlag("false")
		if err != nil || b2 {
			t.Errorf("expected false, got %v, err %v", b2, err)
		}

		_, err = parsePracticeFlag("invalid_flag")
		if err == nil {
			t.Error("expected error for invalid practice flag")
		}
	})

	t.Run("extract_sheet_id_edges", func(t *testing.T) {
		sheetIDPart := strings.Repeat("A", 20) + "_" + strings.Repeat("b", 10)
		urlStr := "https://docs.google.com/spreadsheets/d/" + sheetIDPart + "/edit"
		extracted, err := ExtractSheetID(urlStr)
		if err != nil {
			t.Errorf("unexpected error extracting sheet ID: %v", err)
		}
		if extracted != sheetIDPart {
			t.Errorf("expected %q, got %q", sheetIDPart, extracted)
		}
	})

	t.Run("validate_https_url_edges", func(t *testing.T) {
		validURL := "https://example.com/" + strings.Repeat("path/", 2) + "file.png"
		err := validateHTTPSURL(validURL, true)
		if err != nil {
			t.Errorf("unexpected error for valid HTTPS URL: %v", err)
		}

		errUnsafe := validateHTTPSURL("javascript:alert(1)", true)
		if errUnsafe == nil {
			t.Error("expected error for javascript URL")
		}
	})
}
