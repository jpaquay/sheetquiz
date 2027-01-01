package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR205EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang R205 coverage
	langTests := []struct {
		input string
		want  string
	}{
		{"en-GB", "en"},
		{"fr-CA", "fr"},
		{"english", "en"},
		{"anglais", "en"},
		{"", ""},
		{"unknown-lang", ""},
	}
	for _, tc := range langTests {
		got, _ := NormalizeQuizLang(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// 2. parsePracticeFlag R205 coverage
	flagTests := []struct {
		input string
		want  bool
	}{
		{"true", true},
		{"yes", true},
		{"y", true},
		{"false", false},
		{"no", false},
		{"n", false},
	}
	for _, tc := range flagTests {
		got, _ := parsePracticeFlag(tc.input)
		if got != tc.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 3. ExtractSheetID R205 coverage
	sidTests := []struct {
		input   string
		wantErr bool
	}{
		{"https://docs.google.com/spreadsheets/d/abc123XYZ789_r205_sheet_id/edit", false},
		{"abc123XYZ789_r205_sheet_id", false},
		{"https://invalid-host.com/spreadsheets/d/id/edit", true},
	}
	for _, tc := range sidTests {
		_, err := ExtractSheetID(tc.input)
		if (err != nil) != tc.wantErr {
			t.Errorf("ExtractSheetID(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
	}

	// 4. Concurrent stress under -race
	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en")
			_, _ = parsePracticeFlag("true")
			_, _ = ExtractSheetID("abc123XYZ789_r205_sheet_id")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
