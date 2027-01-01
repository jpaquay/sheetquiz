package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR189EdgesAndRace(t *testing.T) {
	langs := []struct {
		input string
		want  string
	}{
		{"en-US", "en"},
		{"fr-CA", "fr"},
		{"anglais", "en"},
		{"francais", "fr"},
		{"", ""},
		{"unknown", ""},
	}
	for _, tc := range langs {
		got, _ := NormalizeQuizLang(tc.input)
		if got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	flags := []struct {
		input string
		want  bool
	}{
		{"oui", true},
		{"non", false},
		{"waar", true},
		{"onwaar", false},
		{"invalid", false},
	}
	for _, tc := range flags {
		got, _ := parsePracticeFlag(tc.input)
		if got != tc.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	var wg sync.WaitGroup
	workers := 24
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en-GB")
			_, _ = parsePracticeFlag("oui")
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/abc123XYZ789_placeholder/edit")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
