package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR152NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"EN-US", "en", false},
		{"FR-CH", "fr", false},
		{"ANGLAIS", "en", false},
		{"FRENCH", "fr", false},
		{"es", "", true},
		{"it", "", true},
		{"  fr-BE  ", "fr", false},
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

func TestLoaderR152ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"VRAI", true, false},
		{"FAUX", false, false},
		{"JA", true, false},
		{"NEE", false, false},
		{"  1  ", true, false},
		{"  0  ", false, false},
		{"unknown", false, true},
		{"-1", false, true},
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

func TestLoaderR152ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1XyZ9876543210AbCdEfGhIjKlMnOpQrStUvWxYz"
	urlStr := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit"
	extracted, err := ExtractSheetID(urlStr)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", urlStr, extracted, err, sampleID)
	}

	if f, err := ParseFlexibleFloat("  999.88  "); err != nil || f != 999.88 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR152ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR152 Quiz,15\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 16
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = LoadFromURL(context.Background(), srv.URL)
		}()
	}
	wg.Wait()
}
