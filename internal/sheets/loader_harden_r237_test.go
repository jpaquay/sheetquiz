package sheets

import (
	"strings"
	"sync"
	"testing"
)

func TestLoaderR237EdgesAndRace(t *testing.T) {
	// 1. ParseFlexibleFloat edge cases
	floatTests := []struct {
		input    string
		want     float64
		hasError bool
	}{
		{"987.65", 987.65, false},
		{"2,345.67", 2345.67, false},
		{"2.345,67", 2345.67, false},
		{"  42  ", 42.0, false},
		{"invalid-r237", 0, true},
		{"1e2", 100.0, false},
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

	// 2. NormalizeQuizLang and sanitizeSheetText
	lang, err := NormalizeQuizLang("français")
	if err != nil || lang != "fr" {
		t.Errorf("NormalizeQuizLang('français') = (%q, %v), want ('fr', nil)", lang, err)
	}

	imgURL := NormalizeImageURL("  https://example.com/image-r237.png?token=dummy  ")
	if !strings.Contains(imgURL, "image-r237.png") {
		t.Errorf("NormalizeImageURL = %q", imgURL)
	}

	sanitized := sanitizeSheetText("Test\u0000Quiz-R237")
	if strings.Contains(sanitized, "\u0000") {
		t.Errorf("sanitizeSheetText retained null byte: %q", sanitized)
	}

	// 3. DemoQuizForLang and WithPracticeQuestions
	demo := DemoQuizForLang("en")
	if demo == nil || demo.Title == "" {
		t.Fatal("DemoQuizForLang failed")
	}

	withPrac := WithPracticeQuestions(demo, 2, "en")
	if withPrac == nil {
		t.Fatal("WithPracticeQuestions failed")
	}

	// 4. ParseCSV edge cases
	metaCSV := strings.NewReader("title\nQuiz R237\n")
	qCSV := strings.NewReader("type,question,option_a,option_b,correct_option\nmcq,Question R237?,A,B,A\n")
	spec, err := ParseCSV("sheet-r237-id", metaCSV, qCSV)
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if spec.Title != "Quiz R237" {
		t.Errorf("expected title Quiz R237, got %q", spec.Title)
	}

	// 5. Concurrent parsing & matrix operations race test
	var wg sync.WaitGroup
	workers := 35
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			m := [][]any{
				{"header1", "header2"},
				{id, "data-r237"},
			}
			_ = checkMatrixBounds(m, 10, 10)
			_ = anyMatrixToStrings(m)
			_, _ = anyMatrixToStringsBounded(m, 2048)
			_, _ = ParseFlexibleFloat("2,345.67")
			_ = sanitizeSheetText("concurrent-r237")
			_ = isValidBearerToken("Bearer token-r237")
			_ = allASCIIDigits("987654")
			_ = truncateForErr("long-error-string-r237", 8)
			_, _ = NormalizeQuizLang("en")
		}(i)
	}
	wg.Wait()
}
