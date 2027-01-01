package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR132NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en", "en", false},
		{"EN", "en", false},
		{"fr", "fr", false},
		{"FR", "fr", false},
		{"en_US", "en", false},
		{"fr_CA", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"de", "", true},
		{"es-ES", "", true},
		{"unknown", "", true},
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

func TestLoaderR132ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"true", true, false},
		{"TRUE", true, false},
		{"1", true, false},
		{"yes", true, false},
		{"YES", true, false},
		{"oui", true, false},
		{"OUI", true, false},
		{"false", false, false},
		{"FALSE", false, false},
		{"0", false, false},
		{"no", false, false},
		{"NO", false, false},
		{"non", false, false},
		{"NON", false, false},
		{"", false, false},
		{"   ", false, false},
		{"maybe", false, true},
		{"2", false, true},
		{"invalid", false, true},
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

func TestLoaderR132ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1XyZ9876543210AbCdEfGhIjKlMnOpQrStUvWxYzABCDEF"
	url := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit#gid=999"
	extracted, err := ExtractSheetID(url)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", url, extracted, err, sampleID)
	}

	invalidURL := "https://docs.google.com/document/d/" + sampleID + "/edit"
	if _, err := ExtractSheetID(invalidURL); err == nil {
		t.Error("expected error extracting sheet ID from docs URL")
	}

	if f, err := ParseFlexibleFloat("  -42.567  "); err != nil || f != -42.567 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR132ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR132 Quiz,30\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,Yes,No,0,15"))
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
