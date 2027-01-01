package sheets

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoaderHardenR99ConcurrentLoadCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.Write([]byte("title,default_time_sec\nTest Quiz,15"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	workers := 20
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
			defer cancel()
			_, _ = LoadFromURLWithBase(ctx, "1TestSheetID012345678901234567890123456789", srv.URL)
		}()
	}
	wg.Wait()
}

func TestLoaderHardenR99MalformedCSVAndRangeBoundsEdges(t *testing.T) {
	// 1. Malformed CSV with unclosed quotes
	badCSV := `question,correct_option,option_a,option_b
"Unclosed quote row,,OptA,OptB`
	metaCSV := "title,default_time_sec\nRange Quiz,20"
	_, err := ParseCSV("1TestSheetID012345678901234567890123456789", strings.NewReader(metaCSV), strings.NewReader(badCSV))
	if err == nil {
		t.Fatal("expected error for malformed CSV with unclosed quotes")
	}

	// 2. Matrix bounds check with extreme dimensions
	matrix := [][]any{
		{"header1", "header2"},
		{"val1"},
	}
	if err := checkMatrixBounds(matrix, 0, 0); err != nil {
		t.Fatalf("unexpected bounds error for zero limits: %v", err)
	}
	if err := checkMatrixBounds(matrix, 5, 5); err != nil {
		t.Fatalf("unexpected bounds error within limits: %v", err)
	}

	// 3. Float input with invalid/excessive bytes
	_, err = ParseFlexibleFloat("not-a-number")
	if err == nil {
		t.Fatal("expected error parsing non-numeric float string")
	}

	// 4. Validate question type / limits
	spec, err := ParseCSV("1TestSheetID012345678901234567890123456789",
		bytes.NewReader([]byte("title,default_time_sec\nValid Title,15")),
		bytes.NewReader([]byte("question,correct_option,option_a,option_b\nWhat is 1+1?,A,1,2")),
	)
	if err != nil {
		t.Fatalf("unexpected error parsing valid quiz CSV: %v", err)
	}
	if spec.Title != "Valid Title" {
		t.Fatalf("unexpected title: %q", spec.Title)
	}
}
