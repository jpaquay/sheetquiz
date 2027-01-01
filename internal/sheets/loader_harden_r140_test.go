package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR140NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"english", "en", false},
		{"french", "fr", false},
		{"anglais", "en", false},
		{"francais", "fr", false},
		{"en-US", "en", false},
		{"fr-CA", "fr", false},
		{"EN", "en", false},
		{"FR", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"de", "", true},
		{"es", "", true},
		{"invalid-lang", "", true},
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

func TestLoaderR140ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"y", true, false},
		{"yes", true, false},
		{"oui", true, false},
		{"o", true, false},
		{"true", true, false},
		{"1", true, false},
		{"n", false, false},
		{"no", false, false},
		{"non", false, false},
		{"false", false, false},
		{"0", false, false},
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

func TestLoaderR140ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEF"
	url := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit#gid=0"
	extracted, err := ExtractSheetID(url)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", url, extracted, err, sampleID)
	}

	if _, err := ExtractSheetID("https://example.com/not-sheets/" + sampleID); err == nil {
		t.Error("expected error extracting from non-sheets URL")
	}

	if f, err := ParseFlexibleFloat("  -456.789  "); err != nil || f != -456.789 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
	if _, err := ParseFlexibleFloat("not-a-float"); err == nil {
		t.Error("expected error parsing invalid flexible float")
	}
}

func TestLoaderR140ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR140 Quiz,20\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = LoadFromURL(context.Background(), srv.URL+"/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEF/edit")
		}(i)
	}
	wg.Wait()
}
