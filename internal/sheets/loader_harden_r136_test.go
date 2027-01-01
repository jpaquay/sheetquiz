package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR136NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"english", "en", false},
		{"french", "fr", false},
		{"anglais", "en", false},
		{"francais", "fr", false},
		{"en-GB", "en", false},
		{"fr-FR", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"it", "", true},
		{"es", "", true},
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

func TestLoaderR136ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"y", true, false},
		{"Y", true, false},
		{"o", true, false},
		{"O", true, false},
		{"vrai", true, false},
		{"VRAI", true, false},
		{"ja", true, false},
		{"n", false, false},
		{"N", false, false},
		{"faux", false, false},
		{"nee", false, false},
		{"", false, false},
		{"   ", false, false},
		{"unknown", false, true},
		{"42", false, true},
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

func TestLoaderR136ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEF"
	url := "https://docs.google.com/spreadsheets/d/" + sampleID + "/view"
	extracted, err := ExtractSheetID(url)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", url, extracted, err, sampleID)
	}

	invalidURL := "https://docs.google.com/spreadsheets/" + sampleID
	if _, err := ExtractSheetID(invalidURL); err == nil {
		t.Error("expected error extracting sheet ID from invalid URL structure")
	}

	if f, err := ParseFlexibleFloat("  123.456  "); err != nil || f != 123.456 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR136ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR136 Quiz,25\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,Yes,No,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 25
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_, _ = LoadFromURL(ctx, srv.URL)
		}()
	}
	wg.Wait()
}
