package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR185LangAndPracticeEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en", "en", false},
		{"ENGLISh", "en", false},
		{"fr", "fr", false},
		{"français", "fr", false},
		{"", "", false},
		{"de", "", true},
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

	pTests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"yes", true, false},
		{"1", true, false},
		{"false", false, false},
		{"no", false, false},
		{"maybe", false, true},
	}
	for _, tt := range pTests {
		got, err := parsePracticeFlag(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("parsePracticeFlag(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestLoaderR185ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en")
			_, _ = parsePracticeFlag("true")
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
