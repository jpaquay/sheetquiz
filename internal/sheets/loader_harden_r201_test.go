package sheets

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestLoaderR201EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang additional R201 edges
	langTests := []struct {
		input string
		want  string
	}{
		{"en-CA", "en"},
		{"fr-CA", "fr"},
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

	// 2. parsePracticeFlag additional R201 edges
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
		{"ja", true},
		{"false", false},
		{"0", false},
		{"no", false},
		{"non", false},
		{"faux", false},
		{"onwaar", false},
		{"nee", false},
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
		{"sheets.google.com.", true},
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
		{"https://docs.google.com/spreadsheets/d/abc123XYZ789_r201_sheet_id/edit", false},
		{"abc123XYZ789_r201_sheet_id", false},
		{"https://example.com/spreadsheets/d/abc123XYZ789_r201_sheet_id/edit", true},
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
	workers := 32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en-US")
			_, _ = parsePracticeFlag("true")
			_ = isAllowedSheetsHost("sheets.google.com")
			_, _ = ExtractSheetID("abc123XYZ789_r201_sheet_id")
		}(i)
	}
	wg.Wait()
}

func TestLoaderR201ContextTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := LoadFromURLWithBase(ctx, "invalid-url-r201", "https://docs.google.com")
	if err == nil {
		t.Error("expected error for LoadFromURLWithBase with invalid url")
	}
}
