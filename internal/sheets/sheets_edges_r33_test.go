package sheets

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestSheetsEdgesR33ParsingAndLoaderEdges(t *testing.T) {
	t.Run("extract_sheet_id_repeat_and_edge_urls", func(t *testing.T) {
		prefix := strings.Repeat("TestSheetID", 2)
		urlStr := "https://docs.google.com/spreadsheets/d/" + prefix + "-12345/edit#gid=0"
		id, err := ExtractSheetID(urlStr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.HasPrefix(id, prefix) {
			t.Errorf("expected ID starting with %q, got %q", prefix, id)
		}
	})

	t.Run("normalize_quiz_lang_repeat", func(t *testing.T) {
		langInput := strings.Repeat("fr", 1)
		lang, err := NormalizeQuizLang(langInput)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if lang != "fr" {
			t.Errorf("expected 'fr', got %q", lang)
		}
	})

	t.Run("parse_flexible_float_repeat", func(t *testing.T) {
		numStr := strings.Repeat("1", 2) + "." + strings.Repeat("5", 2)
		val, err := ParseFlexibleFloat(numStr)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if val != 11.55 {
			t.Errorf("expected 11.55, got %v", val)
		}
	})

	t.Run("sanitize_sheet_text_repeat_edges", func(t *testing.T) {
		raw := "Hello\u200b " + strings.Repeat("World", 2) + "\x00"
		sanitized := sanitizeSheetText(raw)
		if strings.Contains(sanitized, "\x00") || strings.Contains(sanitized, "\u200b") {
			t.Errorf("expected control/zero-width runes stripped, got %q", sanitized)
		}
		if !strings.Contains(sanitized, "World") {
			t.Errorf("expected 'World' preserved, got %q", sanitized)
		}
	})

	t.Run("safe_http_client_timeout_edges", func(t *testing.T) {
		client := NewSafeHTTPClient(time.Millisecond * 500)
		if client == nil {
			t.Fatal("expected non-nil client")
		}
		oauthClient := newSafeOAuthHTTPClient(time.Millisecond * 500)
		if oauthClient == nil {
			t.Fatal("expected non-nil oauth client")
		}
	})

	t.Run("load_from_url_wrappers_invalid_input", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		invalidURL := "https://" + strings.Repeat("invalid", 3) + ".local/path"
		_, err := LoadFromURL(ctx, invalidURL)
		if err == nil {
			t.Error("expected error for invalid/blocked url, got nil")
		}
	})
}
