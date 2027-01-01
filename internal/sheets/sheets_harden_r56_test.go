package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestSheetsHardenR56Edges(t *testing.T) {
	if got, err := NormalizeQuizLang("  fR-fR  "); err != nil || got != "fr" {
		t.Fatalf("NormalizeQuizLang(fr-fr) = (%q, %v)", got, err)
	}
	if got, err := NormalizeQuizLang("  En-Us  "); err != nil || got != "en" {
		t.Fatalf("NormalizeQuizLang(en-us) = (%q, %v)", got, err)
	}
	if _, err := NormalizeQuizLang("invalid-lang"); err == nil {
		t.Fatal("NormalizeQuizLang should fail on invalid lang")
	}

	if got, err := parsePracticeFlag("  true "); err != nil || !got {
		t.Fatalf("parsePracticeFlag(true) = (%v, %v)", got, err)
	}
	if got, err := parsePracticeFlag("  non "); err != nil || got {
		t.Fatalf("parsePracticeFlag(non) = (%v, %v)", got, err)
	}
	if _, err := parsePracticeFlag("maybe"); err == nil {
		t.Fatal("parsePracticeFlag should fail on invalid flag")
	}

	if !isAllowedSheetsHost("docs.google.com") || !isAllowedSheetsHost("sheets.google.com.") {
		t.Fatal("isAllowedSheetsHost failed")
	}
	if isAllowedSheetsHost("evil.google.com") {
		t.Fatal("isAllowedSheetsHost should be false for evil")
	}

	if id, err := ExtractSheetID("1a2b3c4d5e6f7g8h9i0j-r56"); err != nil || id != "1a2b3c4d5e6f7g8h9i0j-r56" {
		t.Fatalf("ExtractSheetID raw = (%q, %v)", id, err)
	}
	if id, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/1a2b3c4d5e6f7g8h9i0j-r56/edit"); err != nil || id != "1a2b3c4d5e6f7g8h9i0j-r56" {
		t.Fatalf("ExtractSheetID url = (%q, %v)", id, err)
	}
	if _, err := ExtractSheetID("https://evil.com/spreadsheets/d/1a2b3c4d5e6f7g8h9i0j-r56/edit"); err == nil {
		t.Fatal("ExtractSheetID should fail on invalid domain")
	}

	if got := isObfuscatedNumericHost("192.168.1.1"); !got {
		t.Fatal("isObfuscatedNumericHost should be true")
	}
	if got := isObfuscatedNumericHost("example.r56.local"); got {
		t.Fatal("isObfuscatedNumericHost should be false for domain")
	}

	if got := NormalizeImageURL("gs://bucket-r56/object.png"); got != "https://storage.googleapis.com/bucket-r56/object.png" {
		t.Fatalf("NormalizeImageURL gs:// = %q", got)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("col1,col2\nval1,val2"))
	}))
	defer srv.Close()

	_, _ = LoadFromURLWithBase(context.Background(), "1a2b3c4d5e6f7g8h9i0j-r56", srv.URL)
}

func TestSheetsHardenR56ConcurrencyRace(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 10; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				_, _ = NormalizeQuizLang("fr")
				_, _ = parsePracticeFlag("true")
				_ = isAllowedSheetsHost("docs.google.com")
				_ = isObfuscatedNumericHost("10.0.0.1")
				_ = NormalizeImageURL("https://storage.googleapis.com/b/o.png")
			}
		}()
	}
	wg.Wait()
}
