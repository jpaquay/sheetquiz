package sheets

import (
	"sync"
	"testing"
)

func TestLoaderR217EdgesAndRace(t *testing.T) {
	// 1. ParseFlexibleFloat edges
	floatTests := []struct {
		input   string
		want    float64
		wantErr bool
	}{
		{"123.45", 123.45, false},
		{"-42", -42, false},
		{"", 0, true},
		{"abc", 0, true},
	}
	for _, tc := range floatTests {
		got, err := ParseFlexibleFloat(tc.input)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseFlexibleFloat(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 2. truncateForErr edges
	tr := truncateForErr("hello r217 world test string", 10)
	if len(tr) == 0 {
		t.Error("expected non-empty truncated string")
	}

	// 3. NormalizeImageURL edges
	imgURL := NormalizeImageURL("https://example.com/image.png?foo=bar")
	if imgURL == "" {
		t.Error("expected normalized image URL")
	}

	// 4. validateHTTPSURL edges
	err := validateHTTPSURL("https://example.com/secure", true)
	if err != nil {
		t.Errorf("validateHTTPSURL unexpected error: %v", err)
	}

	// 5. sanitizeSheetText edges
	san := sanitizeSheetText("hello\u0000r217\u001fworld")
	if san == "" {
		t.Error("expected sanitized sheet text")
	}

	// 6. Concurrent stress test under -race
	var wg sync.WaitGroup
	workers := 25
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = ParseFlexibleFloat("987.65")
			_ = truncateForErr("concurrent test string r217", 8)
			_ = NormalizeImageURL("https://example.com/photo.jpg")
			_ = sanitizeSheetText("test r217 text")
			_ = allASCIIDigits("123456")
		}(i)
	}
	wg.Wait()
}
