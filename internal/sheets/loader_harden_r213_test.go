package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR213EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang R213 coverage
	langTests := []struct {
		input string
		want  string
	}{
		{"fr-CA", "fr"},
		{"en-GB", "en"},
		{"anglais", "en"},
		{"français", "fr"},
		{"", ""},
		{"unknown-lang", ""},
	}
	for _, tc := range langTests {
		got, _ := NormalizeQuizLang(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// 2. parsePracticeFlag R213 coverage
	flagTests := []struct {
		input string
		want  bool
	}{
		{"yes", true},
		{"no", false},
		{"oui", true},
		{"non", false},
		{"1", true},
		{"0", false},
		{"invalid", false},
	}
	for _, tc := range flagTests {
		got, _ := parsePracticeFlag(tc.input)
		if got != tc.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 3. ExtractSheetID R213 coverage
	sidTests := []struct {
		input   string
		wantErr bool
	}{
		{"https://docs.google.com/spreadsheets/d/sheet_r213_test_1234567890/edit#gid=0", false},
		{"sheet_r213_test_1234567890", false},
		{"https://evil.com/spreadsheets/d/sheet_id/edit", true},
		{"", true},
		{string(make([]byte, 3000)), true},
	}
	for _, tc := range sidTests {
		_, err := ExtractSheetID(tc.input)
		if (err != nil) != tc.wantErr {
			t.Errorf("ExtractSheetID(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
	}

	// 4. Concurrent stress test under -race
	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en-US")
			_, _ = parsePracticeFlag("yes")
			_, _ = ExtractSheetID("sheet_r213_test_1234567890")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
