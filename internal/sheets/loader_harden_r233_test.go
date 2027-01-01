package sheets

import (
	"strings"
	"sync"
	"testing"
)

func TestLoaderR233EdgesAndRace(t *testing.T) {
	// 1. ParseFlexibleFloat edge cases
	floatTests := []struct {
		input    string
		want     float64
		hasError bool
	}{
		{"123.45", 123.45, false},
		{"1,234.56", 1234.56, false},
		{"1.234,56", 1234.56, false},
		{"  789  ", 789.0, false},
		{"invalid-r233", 0, true},
	}
	for _, tc := range floatTests {
		got, err := ParseFlexibleFloat(tc.input)
		if tc.hasError && err == nil {
			t.Errorf("ParseFlexibleFloat(%q) expected error", tc.input)
		}
		if !tc.hasError && (err != nil || got != tc.want) {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.input, got, err, tc.want)
		}
	}

	// 2. NormalizeImageURL and sanitizeSheetText
	imgURL := NormalizeImageURL("  https://example.com/image-r233.png?foo=bar  ")
	if !strings.Contains(imgURL, "image-r233.png") {
		t.Errorf("NormalizeImageURL = %q", imgURL)
	}

	sanitized := sanitizeSheetText("Hello\u0000World-r233")
	if strings.Contains(sanitized, "\u0000") {
		t.Errorf("sanitizeSheetText retained null byte: %q", sanitized)
	}

	// 3. DemoQuizForLang and WithPracticeQuestions
	demo := DemoQuizForLang("fr")
	if demo == nil || demo.Title == "" {
		t.Fatal("DemoQuizForLang failed")
	}

	withPrac := WithPracticeQuestions(demo, 3, "fr")
	if withPrac == nil {
		t.Fatal("WithPracticeQuestions failed")
	}

	// 4. ParseCSV edge cases
	metaCSV := strings.NewReader("title\nQuiz R233\n")
	qCSV := strings.NewReader("type,question,option_a,option_b,correct_option\nmcq,Question R233?,A,B,A\n")
	spec, err := ParseCSV("sheet-r233-id", metaCSV, qCSV)
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if spec.Title != "Quiz R233" {
		t.Errorf("expected title Quiz R233, got %q", spec.Title)
	}

	// 5. Concurrent parsing & matrix operations race test
	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			m := [][]any{
				{"col1", "col2"},
				{id, "val-r233"},
			}
			_ = checkMatrixBounds(m, 10, 10)
			_ = anyMatrixToStrings(m)
			_, _ = anyMatrixToStringsBounded(m, 1024)
			_, _ = ParseFlexibleFloat("1,234.56")
			_ = sanitizeSheetText("test-r233")
			_ = isValidBearerToken("Bearer token-r233")
			_ = allASCIIDigits("123456")
			_ = truncateForErr("long-string-r233", 5)
		}(i)
	}
	wg.Wait()
}
