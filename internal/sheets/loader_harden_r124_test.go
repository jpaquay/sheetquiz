package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR124NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en", "en", false},
		{"FR", "fr", false},
		{"  EN-us  ", "en", false},
		{"fr-FR", "fr", false},
		{"english", "en", false},
		{"francais", "fr", false},
		{"", "", false},
		{"   ", "", false},
		{"es", "", true},
		{"de-DE", "", true},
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

func TestLoaderR124ParsePracticeFlagEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"true", true, false},
		{"1", true, false},
		{"yes", true, false},
		{"oui", true, false},
		{"false", false, false},
		{"0", false, false},
		{"no", false, false},
		{"non", false, false},
		{"", false, false},
		{"maybe", false, true},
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

func TestLoaderR124ExtractSheetIDAndFloatEdges(t *testing.T) {
	validID := "1TestSheetID012345678901234567890123456789"
	id, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/" + validID + "/edit#gid=0")
	if err != nil || id != validID {
		t.Errorf("ExtractSheetID failed: got %q, err %v, want %q", id, err, validID)
	}

	invalidURLs := []string{
		"http://docs.google.com/spreadsheets/d/" + validID + "/edit",
		"https://evil.com/spreadsheets/d/" + validID + "/edit",
		"https://docs.google.com:9000/spreadsheets/d/" + validID + "/edit",
		"",
	}
	for _, u := range invalidURLs {
		if _, err := ExtractSheetID(u); err == nil {
			t.Errorf("ExtractSheetID(%q) expected error, got nil", u)
		}
	}

	if f, err := ParseFlexibleFloat("456.78"); err != nil || f != 456.78 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
	if _, err := ParseFlexibleFloat("not-a-float"); err == nil {
		t.Error("expected error for non-float input")
	}
}

func TestLoaderR124ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR124 Quiz,20\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,15"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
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
