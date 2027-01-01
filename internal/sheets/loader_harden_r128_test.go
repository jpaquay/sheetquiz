package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderR128NormalizeQuizLangEdges(t *testing.T) {
	tests := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{"en-US", "en", false},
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

func TestLoaderR128ParsePracticeFlagEdges(t *testing.T) {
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

func TestLoaderR128ExtractSheetIDAndFloatEdges(t *testing.T) {
	validID := "1AbCdeFgHiJkLmNoPqRsTuVwXyZ0123456789ABCDEF"
	id, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/" + validID + "/edit#gid=123")
	if err != nil || id != validID {
		t.Errorf("ExtractSheetID failed: got %q, err %v, want %q", id, err, validID)
	}

	if f, err := ParseFlexibleFloat("  123.45  "); err != nil || f != 123.45 {
		t.Errorf("ParseFlexibleFloat = %f, err %v", f, err)
	}
}

func TestLoaderR128ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nR128 Quiz,25\n\nquestion,type,option_a,option_b,correct_index,time_sec\nQ1?,mcq,A,B,0,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 15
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
