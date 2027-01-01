package sheets

import (
	"context"
	"net"
	"sync"
	"testing"
)

func TestLoaderR221EdgesAndRace(t *testing.T) {
	// 1. ParseFlexibleFloat edges
	floatTests := []struct {
		input string
		want  float64
		ok    bool
	}{
		{"123.45", 123.45, true},
		{"1,234.56", 1234.56, true},
		{"  789  ", 789, true},
		{"invalid", 0, false},
	}
	for _, tc := range floatTests {
		got, err := ParseFlexibleFloat(tc.input)
		if tc.ok && err != nil {
			t.Errorf("ParseFlexibleFloat(%q) unexpected error: %v", tc.input, err)
		}
		if tc.ok && got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want %v", tc.input, got, tc.want)
		}
	}

	// 2. allASCIIDigits & isThousandsGrouping edges
	if !allASCIIDigits("123456") {
		t.Error("expected true for allASCIIDigits(\"123456\")")
	}
	if allASCIIDigits("123a56") {
		t.Error("expected false for allASCIIDigits(\"123a56\")")
	}
	if !isThousandsGrouping([]string{"1", "234", "567"}) {
		t.Error("expected true for thousands grouping parts")
	}

	// 3. truncateForErr & sanitizeSheetText edges
	truncated := truncateForErr("abcdefghijklmnopqrstuvwxyz", 10)
	if len(truncated) > 15 {
		t.Errorf("truncateForErr result too long: %q", truncated)
	}

	sanitized := sanitizeSheetText("hello\x00world\nline2")
	if sanitized == "" {
		t.Error("sanitizeSheetText produced empty string")
	}

	// 4. NormalizeImageURL edges
	imgURL := NormalizeImageURL("https://example.com/image.png")
	if imgURL != "https://example.com/image.png" {
		t.Errorf("NormalizeImageURL = %q", imgURL)
	}

	// 5. IP & Hostname block checks
	if IsBlockedIP(net.ParseIP("127.0.0.1")) != true {
		t.Error("expected 127.0.0.1 to be blocked IP")
	}
	if isBlockedHostname("localhost") != true {
		t.Error("expected localhost to be blocked hostname")
	}
	if isObfuscatedNumericHost("127.0.0.1") != true {
		t.Error("expected numeric host to be detected")
	}

	// 6. Matrix bounds & bounded string conversion
	matrix := [][]any{
		{"a", "b"},
		{"c", "d"},
	}
	if err := checkMatrixBounds(matrix, 10, 10); err != nil {
		t.Errorf("checkMatrixBounds error: %v", err)
	}
	strMat, err := anyMatrixToStringsBounded(matrix, 1024)
	if err != nil || len(strMat) != 2 {
		t.Errorf("anyMatrixToStringsBounded error: %v", err)
	}

	// 7. Token & Range helpers
	if !isValidBearerToken("valid-token-r221") {
		t.Error("expected valid bearer token check to pass")
	}
	quoted := quoteSheetRange("Sheet1!A1:B10")
	if quoted == "" {
		t.Error("quoteSheetRange returned empty string")
	}

	// 8. Concurrent stress across loader functions under -race
	var wg sync.WaitGroup
	workers := 25
	ctx := context.Background()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			_, _ = ParseFlexibleFloat("1,234.56")
			_ = allASCIIDigits("987654")
			_ = sanitizeSheetText("test-text-r221")
			_ = NormalizeImageURL("https://example.com/pic.jpg")
			_ = IsBlockedIP(net.ParseIP("192.168.1.1"))
			_ = isBlockedHostname("internal.local")
			_ = isValidBearerToken("token-r221")
			_, _ = SafeDialContext(ctx, "tcp", "127.0.0.1:80")
		}(i)
	}
	wg.Wait()
}
