package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR112NormalizeQuizLangAndPractice(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en-GB", "en", false},
		{"FR-ca", "fr", false},
		{"English", "en", false},
		{"Français", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"invalid", "", true},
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
		{"true", true, false},
		{"Oui", true, false},
		{"1", true, false},
		{"false", false, false},
		{"Non", false, false},
		{"0", false, false},
		{"", false, false},
		{"unknown", false, true},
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

func TestLoaderR112ExtractSheetIDEdges(t *testing.T) {
	validID := "1TestSheetID012345678901234567890123456789"
	urlStr := "https://docs.google.com/spreadsheets/d/" + validID + "/edit"
	id, err := ExtractSheetID(urlStr)
	if err != nil || id != validID {
		t.Fatalf("ExtractSheetID(%q) = %q, err: %v, want %q", urlStr, id, err, validID)
	}

	invalidInputs := []string{
		"",
		"abc", // too short for raw ID
		"https://example.com/spreadsheets/d/" + validID,
		"https://docs.google.com/file/d/" + validID,
	}
	for _, u := range invalidInputs {
		if _, err := ExtractSheetID(u); err == nil {
			t.Errorf("ExtractSheetID(%q) expected error, got nil", u)
		}
	}
}

func TestLoaderR112FlexibleFloatAndParsingEdges(t *testing.T) {
	v, err := ParseFlexibleFloat("  1.234,56  ")
	if err != nil || v != 1234.56 {
		t.Errorf("ParseFlexibleFloat = %f, err: %v", v, err)
	}

	v2, err := ParseFlexibleFloat("1,234.56")
	if err != nil || v2 != 1234.56 {
		t.Errorf("ParseFlexibleFloat = %f, err: %v", v2, err)
	}

	if _, err := ParseFlexibleFloat("not-a-number"); err == nil {
		t.Error("expected error for invalid float string")
	}
}

func TestLoaderR112ConcurrentLoadAndParseRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nConcurrent Test Quiz,15\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 25; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = LoadFromURLWithBase(ctx, "https://docs.google.com/spreadsheets/d/1TestSheetID012345678901234567890123456789/edit", srv.URL)
		}()
	}
	wg.Wait()
}
