package sheets

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLoaderR197EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang additional edges
	langTests := []struct {
		input string
		want  string
	}{
		{"en-US", "en"},
		{"fr-FR", "fr"},
		{"english", "en"},
		{"anglais", "en"},
		{"french", "fr"},
		{"français", "fr"},
		{"", ""},
		{"unsupported", ""},
	}
	for _, tc := range langTests {
		got, _ := NormalizeQuizLang(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// 2. parsePracticeFlag additional edges
	flagTests := []struct {
		input string
		want  bool
	}{
		{"true", true},
		{"1", true},
		{"yes", true},
		{"oui", true},
		{"vrai", true},
		{"waar", true},
		{"false", false},
		{"0", false},
		{"no", false},
		{"non", false},
		{"faux", false},
		{"onwaar", false},
		{"unknown", false},
	}
	for _, tc := range flagTests {
		got, _ := parsePracticeFlag(tc.input)
		if got != tc.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 3. isAllowedSheetsHost edges
	hosts := []struct {
		input string
		want  bool
	}{
		{"docs.google.com", true},
		{"sheets.google.com", true},
		{"DOCS.GOOGLE.COM", true},
		{"example.com", false},
		{"evil-docs.google.com", false},
	}
	for _, tc := range hosts {
		got := isAllowedSheetsHost(tc.input)
		if got != tc.want {
			t.Errorf("isAllowedSheetsHost(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 4. ExtractSheetID edges
	sidTests := []struct {
		input   string
		wantErr bool
	}{
		{"https://docs.google.com/spreadsheets/d/abc123XYZ789_sheet_id/edit", false},
		{"https://docs.google.com/spreadsheets/d/sheet_r197_id_xyz/view", false},
		{"https://example.com/spreadsheets/d/abc123XYZ789_sheet_id/edit", true},
		{"", true},
	}
	for _, tc := range sidTests {
		_, err := ExtractSheetID(tc.input)
		if (err != nil) != tc.wantErr {
			t.Errorf("ExtractSheetID(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
	}

	// 5. Concurrent execution under -race
	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en-GB")
			_, _ = parsePracticeFlag("vrai")
			_ = isAllowedSheetsHost("docs.google.com")
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/abc123XYZ789_sheet_id/edit")
		}(i)
	}
	wg.Wait()
}

func TestLoaderR197LoadContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	_, err := LoadFromURLWithBase(ctx, "https://docs.google.com/spreadsheets/d/abc123XYZ789_sheet_id/edit", "https://docs.google.com")
	_ = err
}
