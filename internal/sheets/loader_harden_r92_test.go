package sheets

import (
	"bytes"
	"strings"
	"sync"
	"testing"
)

func TestLoaderHardenR92MalformedCSVAndBounds(t *testing.T) {
	// 1. Malformed CSV / unclosed quotes
	malformedCSV := `question,correct_option,option_a,option_b
"Unclosed quote line,A,Opt1,Opt2`
	_, err := ParseCSV("test-sheet-id-0123456789", strings.NewReader("title\nTest Quiz"), strings.NewReader(malformedCSV))
	if err == nil {
		t.Fatal("expected error for malformed CSV with unclosed quotes")
	}

	// 2. CSV exceeding max columns
	var wideRowBuilder strings.Builder
	wideRowBuilder.WriteString("question,correct_option")
	for i := 0; i < 300; i++ {
		wideRowBuilder.WriteString(",opt")
	}
	wideRowBuilder.WriteString("\nWhat is 2+2?,A")
	for i := 0; i < 300; i++ {
		wideRowBuilder.WriteString(",val")
	}
	_, err = ParseCSV("test-sheet-id-0123456789", strings.NewReader("title\nTest Quiz"), strings.NewReader(wideRowBuilder.String()))
	if err == nil {
		t.Fatal("expected error for CSV exceeding max columns")
	}

	// 3. Invalid UTF-8 bytes in CSV stream
	invalidUTF8CSV := []byte("question,correct_option,option_a,option_b\nWhat is your name?,A,\xff\xfe invalid utf8,Option B")
	_, err = ParseCSV("test-sheet-id-0123456789", strings.NewReader("title\nTest Quiz"), bytes.NewReader(invalidUTF8CSV))
	_ = err

	// 4. Matrix bounds edge cases
	matrix := [][]any{
		{"col1"},
	}
	if err := checkMatrixBounds(matrix, 0, 0); err != nil {
		t.Fatalf("unexpected bounds error with 0 limits: %v", err)
	}
	if err := checkMatrixBounds(matrix, 1, 1); err != nil {
		t.Fatalf("unexpected bounds error: %v", err)
	}
}

func TestLoaderHardenR92UTF8AndSanitizationEdges(t *testing.T) {
	badIDs := []string{
		"sheet\x00id",
		"sheet\u0080id",
		"https://docs.google.com/spreadsheets/d/1TestSheet_ID-0123456789/edit#\x01frag",
	}
	for _, id := range badIDs {
		if _, err := ExtractSheetID(id); err == nil {
			t.Fatalf("ExtractSheetID(%q) expected error for unsafe/control runes", id)
		}
	}

	urls := []string{
		"\"https://drive.google.com/file/d/1234567890abcdef/view\"",
		"='https://storage.googleapis.com/bucket/obj.png'",
		"gs://bucket-r92/sub/file.png",
	}
	for _, u := range urls {
		got := NormalizeImageURL(u)
		if got == "" {
			t.Fatalf("NormalizeImageURL(%q) returned empty string", u)
		}
	}
}

func TestLoaderHardenR92ConcurrentParsingRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 25
	iterations := 40

	metaReader := func() *bytes.Reader {
		return bytes.NewReader([]byte("title,default_time_sec,scoring_mode\nParallel Quiz,15,speed"))
	}
	qReader := func() *bytes.Reader {
		return bytes.NewReader([]byte("question,correct_option,option_a,option_b\nQuestion 1?,A,Alpha,Beta\nQuestion 2?,B,Alpha,Beta"))
	}

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_, _ = ParseCSV("1TestSheet_ID-0123456789", metaReader(), qReader())
				_, _ = ParseFlexibleFloat("1,234.56")
				_ = NormalizeImageURL("https://example.com/img.png")
				_, _ = ExtractSheetID("1TestSheet_ID-0123456789")
			}
		}(i)
	}
	wg.Wait()
}
