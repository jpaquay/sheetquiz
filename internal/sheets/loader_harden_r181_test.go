package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR181SheetIDAndHostEdges(t *testing.T) {
	validURL := "https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit"
	id, err := ExtractSheetID(validURL)
	if err != nil || id != "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789" {
		t.Errorf("ExtractSheetID(%q) = %q, err %v", validURL, id, err)
	}

	invalidURLs := []string{
		"http://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit",
		"https://evil.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit",
		"https://docs.google.com:8443/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit",
		"https://docs.google.com/spreadsheets/d//edit",
		"",
	}
	for _, u := range invalidURLs {
		if _, err := ExtractSheetID(u); err == nil {
			t.Errorf("ExtractSheetID(%q) expected error, got nil", u)
		}
	}

	if !isAllowedSheetsHost("docs.google.com.") {
		t.Error("expected true for trailing dot docs.google.com.")
	}
	if !isAllowedSheetsHost("SHEETS.GOOGLE.COM") {
		t.Error("expected true for uppercase sheets.google.com")
	}
	if isAllowedSheetsHost("maliciousdocs.google.com") {
		t.Error("expected false for subdomain prefix attack")
	}
}

func TestLoaderR181FlexibleFloatEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    float64
		wantErr bool
	}{
		{"42", 42.0, false},
		{" 3.14 ", 3.14, false},
		{"-0.001", -0.001, false},
		{"1.23e2", 123.0, false},
		{"", 0, true},
		{"abc", 0, true},
	}
	for _, tt := range tests {
		got, err := ParseFlexibleFloat(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseFlexibleFloat(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestLoaderR181ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 24
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit")
			_, _ = NormalizeQuizLang("EN")
			_, _ = parsePracticeFlag("yes")
			_, _ = ParseFlexibleFloat("99.99")
			_ = isAllowedSheetsHost("docs.google.com")
		}(i)
	}
	wg.Wait()
}
