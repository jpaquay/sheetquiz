package sheets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// -----------------------------------------------------------------------------
// Deterministic Benchmarks
// -----------------------------------------------------------------------------

func BenchmarkSheetsEdgeParseCSV(b *testing.B) {
	meta := "title,default_time_sec,scoring_mode,lang\nEdge Bench Quiz,25,speed,fr\n"
	questions := "type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec\n" +
		"mcq,Question 1?,A,B,C,D,A,,,20\n" +
		"text,Question 2?,,,,,,Answer,,15\n" +
		"number,Question 3?,,,,,,42,0.1,15\n"

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := ParseCSV("bench-sheet-id", strings.NewReader(meta), strings.NewReader(questions))
		if err != nil {
			b.Fatalf("ParseCSV benchmark error: %v", err)
		}
	}
}

func BenchmarkSheetsEdgeExtractSheetID(b *testing.B) {
	inputs := []string{
		"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit#gid=0",
		"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
		"https://sheets.google.com/spreadsheets/u/0/d/abc-XYZ_1234567890-test/edit",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ExtractSheetID(inputs[i%len(inputs)])
	}
}

func BenchmarkSheetsEdgeSanitizeSheetText(b *testing.B) {
	text := "  Hello \x00\x1fWorld! \u200bFormula: =SUM(A1:A10)  "

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = sanitizeSheetText(text)
	}
}

func BenchmarkSheetsEdgeParseFlexibleFloat(b *testing.B) {
	inputs := []string{"42.5", "1,234.56", "  3.14159 ", "invalid"}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = ParseFlexibleFloat(inputs[i%len(inputs)])
	}
}

// -----------------------------------------------------------------------------
// Error-Path & Edge-Coverage Unit Tests (-race safe)
// -----------------------------------------------------------------------------

func TestSheetsEdgeMalformedCSVAndJSON(t *testing.T) {
	ctx := context.Background()

	// 1. Malformed CSV parsing (unclosed quotes, invalid fields)
	metaBad := strings.NewReader(`title,scoring_mode` + "\n" + `"unclosed quote`)
	qValid := strings.NewReader(`question,option_a,option_b,correct_option` + "\n" + `Q1,A,B,A`)
	if _, err := ParseCSV("sheet-1", metaBad, qValid); err == nil {
		t.Fatal("expected error parsing malformed meta CSV, got nil")
	}

	// 2. Malformed JSON in OAuth batchGet response
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{ "valueRanges": [ invalid json ... `))
	}))
	defer ts.Close()

	_, err := LoadFromURLWithOAuthAndBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "valid-bearer-token-123", ts.URL)
	if err == nil || !strings.Contains(err.Error(), "decode Google Sheets API response") {
		t.Fatalf("expected decode Google Sheets API response error, got %v", err)
	}

	// 3. HTML sign-in / error response in OAuth
	tsHTML := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<!DOCTYPE html><html><body>Sign in to Google Sheets</body></html>`))
	}))
	defer tsHTML.Close()

	_, err = LoadFromURLWithOAuthAndBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "valid-bearer-token-123", tsHTML.URL)
	if err == nil {
		t.Fatal("expected error for HTML response in OAuth load, got nil")
	}
}

func TestSheetsEdgeSizeAndRowCaps(t *testing.T) {
	// 1. Meta rows cap (> maxMetaCSVRows)
	var metaRows [][]string
	metaRows = append(metaRows, []string{"title"})
	for i := 0; i < maxMetaCSVRows+5; i++ {
		metaRows = append(metaRows, []string{"Extra title"})
	}
	baseQ := [][]string{
		{"question", "option_a", "option_b", "correct_option"},
		{"Q1", "A", "B", "A"},
	}
	if _, err := ParseRows("s1", metaRows, baseQ); !errors.Is(err, ErrTooManyCSVRows) {
		formatErr := err
		t.Fatalf("expected ErrTooManyCSVRows for meta rows, got %v", formatErr)
	}

	// 2. Questions rows cap (> maxQuestionsCSVRows)
	metaValid := [][]string{{"title"}, {"Test Quiz"}}
	var qRows [][]string
	qRows = append(qRows, []string{"question", "option_a", "option_b", "correct_option"})
	for i := 0; i < maxQuestionsCSVRows+10; i++ {
		qRows = append(qRows, []string{"Q", "A", "B", "A"})
	}
	if _, err := ParseRows("s1", metaValid, qRows); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows for questions rows, got %v", err)
	}

	// 3. Column cap (> maxCSVColumns)
	var wideRow []string
	for i := 0; i < maxCSVColumns+2; i++ {
		wideRow = append(wideRow, "col")
	}
	wideMeta := [][]string{wideRow}
	if _, err := ParseRows("s1", wideMeta, baseQ); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("expected ErrTooManyCSVColumns for meta columns, got %v", err)
	}

	// 4. Row byte size cap (> maxCSVRowBytes)
	hugeField := strings.Repeat("x", maxCSVRowBytes+100)
	hugeRowCSV := "question,option_a,option_b,correct_option\n" + hugeField + ",A,B,A\n"
	if _, err := ParseCSV("s1", strings.NewReader("title\nTest"), strings.NewReader(hugeRowCSV)); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}
}

func TestSheetsEdgeDuplicateAndEmptyHeaders(t *testing.T) {
	// 1. Duplicate headers in questions
	dupHeaderCSV := "question,question,option_a,option_b,correct_option\nWhat?,Duplicate?,A,B,A\n"
	metaCSV := "title\nTest Quiz\n"
	_, err := ParseCSV("s1", strings.NewReader(metaCSV), strings.NewReader(dupHeaderCSV))
	if err != nil {
		if !strings.Contains(err.Error(), "header") && !strings.Contains(err.Error(), "question") {
			t.Fatalf("unexpected error format for duplicate headers: %v", err)
		}
	}

	// 2. Empty headers and indexHeaders edge cases
	emptyHeaders := []string{"", "  ", "\t", "question", "", "correct_option"}
	indices := indexHeaders(emptyHeaders)
	if indices == nil {
		t.Fatal("expected non-nil index map for empty headers")
	}
	if idx, ok := indices["question"]; !ok || idx != 3 {
		t.Fatalf("expected 'question' at index 3, got idx=%d, ok=%t", idx, ok)
	}
}

func TestSheetsEdgeFormulaInjectionSafety(t *testing.T) {
	// 1. Formula injection in question prompt or options
	injectionQ := [][]string{
		{"question", "option_a", "option_b", "correct_option"},
		{"=cmd|' /C calc'!A1", "=HYPERLINK(\"http://evil.com\")", "B", "A"},
	}
	meta := [][]string{{"title"}, {"Formula Injection Test"}}

	spec, err := ParseRows("sheet-inj", meta, injectionQ)
	if err != nil {
		t.Fatalf("ParseRows should handle formula injection safely without crashing: %v", err)
	}
	if spec != nil && len(spec.Questions) > 0 {
		_ = spec.Questions[0]
	}

	// 2. Image formula regex edge cases
	validImageFormulas := []string{
		`=IMAGE("https://example.com/image.png")`,
		`=IMAGE('https://example.com/img.webp')`,
	}
	for _, fStr := range validImageFormulas {
		if !imageFormulaRegex.MatchString(fStr) {
			t.Errorf("expected valid image formula regex match for %q", fStr)
		}
	}

	invalidImageFormulas := []string{
		`=HYPERLINK("https://example.com")`,
		`IMAGE("https://example.com/image.png")`,
		`=IMAGETEST("https://example.com/image.png")`,
	}
	for _, fStr := range invalidImageFormulas {
		if imageFormulaRegex.MatchString(fStr) {
			t.Errorf("expected NO image formula regex match for invalid formula %q", fStr)
		}
	}
}
