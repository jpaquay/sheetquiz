package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR116NormalizeAndPracticeEdges(t *testing.T) {
	langs := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"EN-US", "en", false},
		{"fr-FR", "fr", false},
		{"  ENGLISH  ", "en", false},
		{"francais", "fr", false},
		{"", "", false},
		{"de-DE", "", true},
		{"es", "", true},
	}
	for _, tt := range langs {
		got, err := NormalizeQuizLang(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("NormalizeQuizLang(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}

	flags := []struct {
		input   string
		want    bool
		wantErr bool
	}{
		{"oui", true, false},
		{"yes", true, false},
		{"1", true, false},
		{"non", false, false},
		{"false", false, false},
		{"0", false, false},
		{"", false, false},
		{"maybe", false, true},
	}
	for _, tt := range flags {
		got, err := parsePracticeFlag(tt.input)
		if (err != nil) != tt.wantErr {
			t.Errorf("parsePracticeFlag(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
		}
		if !tt.wantErr && got != tt.want {
			t.Errorf("parsePracticeFlag(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}

func TestLoaderR116ExtractSheetIDAndFloatEdges(t *testing.T) {
	validID := "1TestSheetID012345678901234567890123456789"
	id, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/" + validID + "/edit#gid=0")
	if err != nil || id != validID {
		t.Errorf("ExtractSheetID failed: got %q, err %v, want %q", id, err, validID)
	}

	invalidURLs := []string{
		"http://docs.google.com/spreadsheets/d/" + validID + "/edit",
		"https://evil.com/spreadsheets/d/" + validID + "/edit",
		"https://docs.google.com:8443/spreadsheets/d/" + validID + "/edit",
		"",
	}
	for _, u := range invalidURLs {
		if _, err := ExtractSheetID(u); err == nil {
			t.Errorf("ExtractSheetID(%q) expected error, got nil", u)
		}
	}

	if f, err := ParseFlexibleFloat("42.5"); err != nil || f != 42.5 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
	if _, err := ParseFlexibleFloat(""); err == nil {
		t.Error("expected error for empty float input")
	}
}

func TestLoaderR116ConcurrentRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR116 Quiz,20\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,Yes,No,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _ = LoadFromURLWithBase(ctx, "https://docs.google.com/spreadsheets/d/1TestSheetID012345678901234567890123456789/edit", srv.URL)
		}()
	}
	wg.Wait()
}
