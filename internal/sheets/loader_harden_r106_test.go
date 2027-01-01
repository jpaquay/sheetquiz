package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestLoaderHardenR106NormalizeAndExtractEdges(t *testing.T) {
	// Test NormalizeQuizLang variants
	if lang, err := NormalizeQuizLang("FRENCH"); err != nil || lang != "fr" {
		t.Fatalf("expected fr, got %q, err: %v", lang, err)
	}
	if lang, err := NormalizeQuizLang("en-US"); err != nil || lang != "en" {
		t.Fatalf("expected en, got %q, err: %v", lang, err)
	}
	if _, err := NormalizeQuizLang("invalid-lang"); err == nil {
		t.Fatal("expected error for invalid language")
	}

	// Test ExtractSheetID edge inputs
	if _, err := ExtractSheetID(""); err == nil {
		t.Fatal("expected error for empty raw ID")
	}
	if _, err := ExtractSheetID("https://example.com/spreadsheets/d/abc"); err == nil {
		t.Fatal("expected error for non-google host")
	}
	if _, err := ExtractSheetID("1TestSheetID012345678901234567890123456789"); err != nil {
		t.Fatalf("unexpected error for raw ID: %v", err)
	}
}

func TestLoaderHardenR106FlexibleFloatAndPracticeEdges(t *testing.T) {
	// Flexible float parsing
	if v, err := ParseFlexibleFloat("1.234,56"); err != nil || v != 1234.56 {
		t.Fatalf("unexpected float parse result: %f, err: %v", v, err)
	}
	if v, err := ParseFlexibleFloat("1,234.56"); err != nil || v != 1234.56 {
		t.Fatalf("unexpected float parse result: %f, err: %v", v, err)
	}
	if _, err := ParseFlexibleFloat("1_000"); err == nil {
		t.Fatal("expected error for underscore separator in float")
	}

	// Practice questions
	pq := PracticeQuestionsForLang("fr", 2, true)
	if len(pq) != 2 {
		t.Fatalf("expected 2 practice questions, got %d", len(pq))
	}

	demo := DemoQuizForLang("fr")
	cloned := WithPracticeQuestions(demo, 1, "fr")
	if len(cloned.Questions) != len(demo.Questions)+1 {
		t.Fatalf("expected cloned questions length %d, got %d", len(demo.Questions)+1, len(cloned.Questions))
	}
}

func TestLoaderHardenR106ConcurrentLoadRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("title,default_time_sec\nConcurrent Quiz,10"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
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
