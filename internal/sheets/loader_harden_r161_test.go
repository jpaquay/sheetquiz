package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR161NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"EN-US", "en", false},
		{"FR-CA", "fr", false},
		{"ENGLISH", "en", false},
		{"FRANCAIS", "fr", false},
		{"es", "", true},
		{"it", "", true},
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

func TestLoaderR161ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"VRAI", true, false},
		{"FAUX", false, false},
		{"OUI", true, false},
		{"NON", false, false},
		{"  true  ", true, false},
		{"  false  ", false, false},
		{"unknown", false, true},
		{"-123", false, true},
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

func TestLoaderR161ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789R161"
	urlStr := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit#gid=0"
	extracted, err := ExtractSheetID(urlStr)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", urlStr, extracted, err, sampleID)
	}

	if f, err := ParseFlexibleFloat("  9876.54  "); err != nil || f != 9876.54 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR161ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR161 Quiz,15\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,1,10"))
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
