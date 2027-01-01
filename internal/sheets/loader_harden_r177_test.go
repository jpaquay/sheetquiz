package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR177NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en", "en", false},
		{"EN", "en", false},
		{"fr", "fr", false},
		{"FR", "fr", false},
		{"en-US", "en", false},
		{"fr_CA", "fr", false},
		{"english", "en", false},
		{"french", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"de", "", true},
		{"es-ES", "", true},
		{"unknown-lang", "", true},
	}
	for _, tt := range tests {
		got, err := NormalizeQuizLang(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("NormalizeQuizLang(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestLoaderR177ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"true", true, false},
		{"TRUE", true, false},
		{"1", true, false},
		{"yes", true, false},
		{"oui", true, false},
		{"waar", true, false},
		{"ja", true, false},
		{"false", false, false},
		{"FALSE", false, false},
		{"0", false, false},
		{"no", false, false},
		{"non", false, false},
		{"onwaar", false, false},
		{"nee", false, false},
		{"", false, false},
		{"   ", false, false},
		{"maybe", false, true},
		{"2", false, true},
	}
	for _, tt := range tests {
		got, err := parsePracticeFlag(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("parsePracticeFlag(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestLoaderR177ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	urlStr := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit"
	extracted, err := ExtractSheetID(urlStr)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", urlStr, extracted, err, sampleID)
	}

	if _, err := ParseFlexibleFloat("  123.456  "); err != nil {
		t.Errorf("ParseFlexibleFloat failed: %v", err)
	}
	if _, err := ParseFlexibleFloat("invalid"); err == nil {
		t.Error("expected error parsing invalid float")
	}
}

func TestLoaderR177ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en-US")
			_, _ = NormalizeQuizLang("fr_FR")
			_, _ = parsePracticeFlag("true")
			_, _ = parsePracticeFlag("false")
			_, _ = ParseFlexibleFloat("987.65")
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit")
		}(i)
	}
	wg.Wait()
}
