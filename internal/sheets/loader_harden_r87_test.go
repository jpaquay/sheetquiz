package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestLoaderHardenR87EdgeCasesAndExtraction(t *testing.T) {
	langs := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"fr", "fr", false},
		{"FR-ca", "fr", false},
		{"fr_FR", "fr", false},
		{"french", "fr", false},
		{"français", "fr", false},
		{"en", "en", false},
		{"en-US", "en", false},
		{"english", "en", false},
		{"", "", false},
		{"german", "", true},
	}
	for _, tc := range langs {
		got, err := NormalizeQuizLang(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("NormalizeQuizLang(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("NormalizeQuizLang(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	flags := []struct {
		in      string
		want    bool
		wantErr bool
	}{
		{"true", true, false},
		{"yes", true, false},
		{"oui", true, false},
		{"vrai", true, false},
		{"1", true, false},
		{"false", false, false},
		{"no", false, false},
		{"non", false, false},
		{"faux", false, false},
		{"0", false, false},
		{"", false, false},
		{"maybe", false, true},
	}
	for _, tc := range flags {
		got, err := parsePracticeFlag(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parsePracticeFlag(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Fatalf("parsePracticeFlag(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	if _, err := ExtractSheetID(""); err == nil {
		t.Fatal("expected error for empty sheet ID/URL")
	}
	if _, err := ExtractSheetID("https://evil.com/spreadsheets/d/1TestSheet_ID-0123456789/edit"); err == nil {
		t.Fatal("expected error for unauthorized domain")
	}
	if _, err := ExtractSheetID(strings.Repeat("a", 3000)); err == nil {
		t.Fatal("expected error for oversized URL")
	}
}

func TestLoaderHardenR87ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 32
	iterations := 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_, _ = NormalizeQuizLang("fr-CA")
				_, _ = parsePracticeFlag("true")
				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1TestSheet_ID-0123456789/edit")
				_ = isAllowedSheetsHost("docs.google.com")
			}
		}(i)
	}
	wg.Wait()
}

func TestLoaderHardenR87FetchErrorPaths(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("Forbidden"))
	}))
	defer server.Close()

	ctx := context.Background()
	const validID = "1TestSheet_ID-0123456789"
	url := server.URL + "/spreadsheets/d/" + validID + "/edit"

	_, err := LoadFromURLWithBase(ctx, url, server.URL)
	if err == nil {
		t.Fatal("expected error when fetching from server returning 403")
	}
}
