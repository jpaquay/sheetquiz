package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR148NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en-US", "en", false},
		{"fr-CA", "fr", false},
		{"FRANÇAIS", "fr", false},
		{"francais", "fr", false},
		{"ENGLISH", "en", false},
		{"de", "", true},
		{"jp", "", true},
		{"  en-GB  ", "en", false},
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

func TestLoaderR148ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"YES", true, false},
		{"OUI", true, false},
		{"  TRUE  ", true, false},
		{"NO", false, false},
		{"NON", false, false},
		{"  FALSE  ", false, false},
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

func TestLoaderR148ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEF"
	urlStr := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit?usp=sharing"
	extracted, err := ExtractSheetID(urlStr)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", urlStr, extracted, err, sampleID)
	}

	if f, err := ParseFlexibleFloat("  123.45  "); err != nil || f != 123.45 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}

	if _, err := ParseFlexibleFloat(""); err == nil {
		t.Error("expected error for empty float input")
	}
}

func TestLoaderR148ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR148 Quiz,12\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,X,Y,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 15
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = LoadFromURL(context.Background(), srv.URL)
		}()
	}
	wg.Wait()
}
