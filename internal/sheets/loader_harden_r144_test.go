package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLoaderR144NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"english", "en", false},
		{"french", "fr", false},
		{"en-GB", "en", false},
		{"fr-FR", "fr", false},
		{"  ENGLISH  ", "en", false},
		{"  FRENCH  ", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"it", "", true},
		{"es", "", true},
		{"badlang", "", true},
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

func TestLoaderR144ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"yes", true, false},
		{"oui", true, false},
		{"true", true, false},
		{"1", true, false},
		{"no", false, false},
		{"non", false, false},
		{"false", false, false},
		{"0", false, false},
		{"", false, false},
		{"   ", false, false},
		{"maybe", false, true},
		{"99", false, true},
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

func TestLoaderR144ExtractSheetIDAndFloatEdges(t *testing.T) {
	sampleID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789ABCDEF"
	url := "https://docs.google.com/spreadsheets/d/" + sampleID + "/edit"
	extracted, err := ExtractSheetID(url)
	if err != nil || extracted != sampleID {
		t.Errorf("ExtractSheetID(%q) = %q, err %v, want %q", url, extracted, err, sampleID)
	}

	if _, err := ExtractSheetID("https://malicious.com/spreadsheets/d/" + sampleID); err == nil {
		t.Error("expected error for non-google sheets host")
	}

	if f, err := ParseFlexibleFloat("  987.654  "); err != nil || f != 987.654 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
	if _, err := ParseFlexibleFloat("xyz"); err == nil {
		t.Error("expected error for invalid float")
	}
}

func TestLoaderR144ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR144 Quiz,15\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = LoadFromURL(context.Background(), srv.URL)
		}()
	}
	wg.Wait()
}
