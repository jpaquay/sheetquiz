package sheets

import (
	"context"
	"net"
	"sync"
	"testing"
)

func TestLoaderR229EdgesAndRace(t *testing.T) {
	// 1. NormalizeQuizLang edge cases
	langTests := []struct {
		input    string
		want     string
		hasError bool
	}{
		{"en", "en", false},
		{"FR", "fr", false},
		{"  english  ", "en", false},
		{"français", "fr", false},
		{"", "", false},
		{"invalid-lang-r229", "", true},
	}
	for _, tc := range langTests {
		got, err := NormalizeQuizLang(tc.input)
		if tc.hasError && err == nil {
			t.Errorf("NormalizeQuizLang(%q) expected error, got nil", tc.input)
		}
		if !tc.hasError && err != nil {
			t.Errorf("NormalizeQuizLang(%q) unexpected error: %v", tc.input, err)
		}
		if !tc.hasError && got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	// 2. parsePracticeFlag edge cases
	practiceTests := []struct {
		input    string
		want     bool
		hasError bool
	}{
		{"true", true, false},
		{"1", true, false},
		{"yes", true, false},
		{"false", false, false},
		{"0", false, false},
		{"", false, false},
		{"maybe-r229", false, true},
	}
	for _, tc := range practiceTests {
		got, err := parsePracticeFlag(tc.input)
		if tc.hasError && err == nil {
			t.Errorf("parsePracticeFlag(%q) expected error", tc.input)
		}
		if !tc.hasError && (err != nil || got != tc.want) {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want (%v, nil)", tc.input, got, err, tc.want)
		}
	}

	// 3. ExtractSheetID edge cases
	sheetIDTests := []struct {
		input    string
		want     string
		hasError bool
	}{
		{"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", false},
		{"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", false},
	}
	for _, tc := range sheetIDTests {
		got, err := ExtractSheetID(tc.input)
		if tc.hasError && err == nil {
			t.Errorf("ExtractSheetID(%q) expected error", tc.input)
		}
		if !tc.hasError && (err != nil || got != tc.want) {
			t.Errorf("ExtractSheetID(%q) = (%q, %v), want (%q, nil)", tc.input, got, err, tc.want)
		}
	}

	// 4. IP and Hostname security checks
	if !IsBlockedIP(net.ParseIP("127.0.0.1")) {
		t.Error("expected 127.0.0.1 to be blocked IP")
	}
	if !isBlockedHostname("localhost") {
		t.Error("expected localhost to be blocked hostname")
	}
	if !isObfuscatedNumericHost("127.0.0.1") {
		t.Error("expected numeric host detection")
	}

	// 5. Matrix bounds and bounded string conversion
	matrix := [][]any{
		{"header1-r229", "header2-r229"},
		{123, 456},
	}
	if err := checkMatrixBounds(matrix, 10, 10); err != nil {
		t.Errorf("checkMatrixBounds failed: %v", err)
	}
	strMat, err := anyMatrixToStringsBounded(matrix, 2048)
	if err != nil || len(strMat) != 2 {
		t.Errorf("anyMatrixToStringsBounded failed: %v", err)
	}

	// 6. Demo quiz generation
	demo := DemoQuizForLang("en")
	if demo == nil || demo.Title == "" {
		t.Error("DemoQuizForLang failed")
	}

	// 7. Concurrency race test across loader functions
	var wg sync.WaitGroup
	workers := 30
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = NormalizeQuizLang("en")
			_, _ = parsePracticeFlag("true")
			_, _ = ExtractSheetID("1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms")
			_ = IsBlockedIP(net.ParseIP("127.0.0.1"))
			_ = isBlockedHostname("localhost")
			_ = isObfuscatedNumericHost("127.0.0.1")
			_ = sanitizeSheetText("test-r229-sanitize")
			_ = truncateForErr("long-string-r229", 5)
			_ = DemoQuizForLang("en")
			_, _ = anyMatrixToStringsBounded(matrix, 1024)
		}(i)
	}
	wg.Wait()

	_ = context.TODO()
}
