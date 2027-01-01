package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR209EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang R209 coverage
	langTests := []struct {
		input string
		want  string
	}{
		{"fr-FR", "fr"},
		{"en-US", "en"},
		{"francais", "fr"},
		{"english", "en"},
		{"unknown", ""},
		{"", ""},
	}
	for _, tc := range langTests {
		got, _ := NormalizeQuizLang(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// 2. parsePracticeFlag R209 coverage
	flagTests := []struct {
		input string
		want  bool
	}{
		{"1", true},
		{"0", false},
		{"TRUE", true},
		{"FALSE", false},
		{"yes", true},
		{"no", false},
		{"invalid", false},
	}
	for _, tc := range flagTests {
		got, _ := parsePracticeFlag(tc.input)
		if got != tc.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 3. ExtractSheetID R209 coverage
	sidTests := []struct {
		input   string
		wantErr bool
	}{
		{"https://docs.google.com/spreadsheets/d/sheet_r209_abc_123456789/edit#gid=0", false},
		{"sheet_r209_abc_123456789", false},
		{"https://malicious-site.com/spreadsheets/d/sheet_id/edit", true},
		{"", true},
	}
	for _, tc := range sidTests {
		_, err := ExtractSheetID(tc.input)
		if (err != nil) != tc.wantErr {
			t.Errorf("ExtractSheetID(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
	}

	// 4. Concurrent stress under -race
	var wg sync.WaitGroup
	workers := 25
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("fr-CA")
			_, _ = parsePracticeFlag("false")
			_, _ = ExtractSheetID("sheet_r209_abc_123456789")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
