package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR173NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"ENGLISH", "en", false},
		{"FRENCH", "fr", false},
		{"  EN-US  ", "en", false},
		{"  FR-FR  ", "fr", false},
		{"SPANISH", "", true},
		{"", "", false},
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

func TestLoaderR173ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"OUI", true, false},
		{"NON", false, false},
		{"VRAI", true, false},
		{"FAUX", false, false},
		{"TRUE", true, false},
		{"FALSE", false, false},
		{"maybe", false, true},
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

func TestLoaderR173ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789R173"
	urlStr := "https://docs.google.com/spreadsheets/d/" + sampleID + "/copy"
	extracted, err := ExtractSheetID(urlStr)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", urlStr, extracted, err, sampleID)
	}

	if f, err := ParseFlexibleFloat("  1,234.56  "); err != nil || f != 1234.56 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR173ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR173 Quiz,15\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,1,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 24
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = LoadFromURL(context.Background(), srv.URL)
		}()
	}
	wg.Wait()
}
