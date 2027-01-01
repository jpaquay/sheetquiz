package sheets

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSheetsHardenR81ConcurrentHelpersRace(t *testing.T) {
	var wg sync.WaitGroup
	workers := 40
	iterations := 50

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				_, _ = NormalizeQuizLang("fr-CA")
				_, _ = NormalizeQuizLang("English")
				_, _ = NormalizeQuizLang("invalid_lang")

				_, _ = parsePracticeFlag("true")
				_, _ = parsePracticeFlag("0")
				_, _ = parsePracticeFlag("maybe")

				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1TestSheet_ID-0123456789/edit")
				_, _ = ExtractSheetID("invalid_id")

				_ = NormalizeImageURL("https://example.com/img.png")
				_ = NormalizeImageURL("gs://bucket/img.png")

				_, _ = ParseFlexibleFloat("1,234.56")
				_, _ = ParseFlexibleFloat("1e3")
				_, _ = ParseFlexibleFloat("abc")

				_ = quoteSheetRange("Sheet 1's Data")
				_ = quoteSheetRange("Tab#Name")

				_ = isValidBearerToken("token123ABC-_.")
				_ = isValidBearerToken("invalid\ntoken")

				_ = isAllowedSheetsHost("docs.google.com")
				_ = isAllowedSheetsHost("evil.docs.google.com")

				_ = IsBlockedIP(net.ParseIP("127.0.0.1"))
				_ = IsBlockedIP(net.ParseIP("10.0.0.1"))
				_ = IsBlockedIP(net.ParseIP("8.8.8.8"))

				_ = isBlockedHostname("localhost")
				_ = isBlockedHostname("127.0.0.1")
				_ = isBlockedHostname("example.com")

				_ = isObfuscatedNumericHost("0127.0.0.1")
				_ = isObfuscatedNumericHost("0x7f000001")
				_ = isObfuscatedNumericHost("2130706433")
			}
		}(i)
	}
	wg.Wait()
}

func TestSheetsHardenR81NormalizeImageURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"clean_https", "https://example.com/image.png", "https://example.com/image.png"},
		{"clean_http", "http://example.com/image.jpg", "http://example.com/image.jpg"},
		{"gs_uri", "gs://bucket-r81/image.png", "https://storage.googleapis.com/bucket-r81/image.png"},
		{"relative_path", "/images/pic.png", "/images/pic.png"},
		{"empty", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeImageURL(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSheetsHardenR81ParseFlexibleFloat(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    float64
		wantErr bool
	}{
		{"integer", "42", 42.0, false},
		{"decimal", "123.45", 123.45, false},
		{"thousands_comma", "1,234,567.89", 1234567.89, false},
		{"scientific_notation", "1.5e2", 150.0, false},
		{"whitespace_padded", "  -99.5  ", -99.5, false},
		{"empty", "", 0, true},
		{"alpha", "abc", 0, true},
		{"malformed_commas", "1,23,4", 0, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseFlexibleFloat(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ParseFlexibleFloat(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("ParseFlexibleFloat(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestSheetsHardenR81MatrixBoundsAndBounded(t *testing.T) {
	matrix := [][]any{
		{"col1", "col2"},
		{1, 2},
		{3, 4},
	}

	err := checkMatrixBounds(matrix, 10, 10)
	if err != nil {
		t.Fatalf("unexpected bounds error: %v", err)
	}

	err = checkMatrixBounds(matrix, 1, 10)
	if err == nil {
		t.Fatal("expected max rows exceeded error")
	}

	err = checkMatrixBounds(matrix, 10, 1)
	if err == nil {
		t.Fatal("expected max cols exceeded error")
	}

	strs, err := anyMatrixToStringsBounded(matrix, 1000)
	if err != nil {
		t.Fatalf("unexpected anyMatrixToStringsBounded error: %v", err)
	}
	if len(strs) != 3 || len(strs[0]) != 2 {
		t.Fatalf("unexpected bounded matrix result: %v", strs)
	}

	_, err = anyMatrixToStringsBounded(matrix, 2)
	if err == nil {
		t.Fatal("expected byte limit exceeded error")
	}
}

func TestSheetsHardenR81QuoteSheetRangeAndToken(t *testing.T) {
	quoted := quoteSheetRange("Data's Tab")
	if quoted != "'Data''s Tab'" {
		t.Fatalf("quoteSheetRange = %q, want %q", quoted, "'Data''s Tab'")
	}

	if !isValidBearerToken("abc123XYZ-_.") {
		t.Fatal("expected valid bearer token")
	}
	if isValidBearerToken("invalid\ntoken") {
		t.Fatal("expected invalid bearer token with newline")
	}
	if isValidBearerToken("") {
		t.Fatal("expected empty token to be invalid")
	}
}

func TestSheetsHardenR81LoadFromURLWithBaseTimeoutAndContext(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(20 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("id,title\n"))
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Millisecond)
	defer cancel()

	const validID = "1TestSheet_ID-0123456789"
	url := server.URL + "/spreadsheets/d/" + validID + "/edit"

	_, err := LoadFromURLWithBase(ctx, url, server.URL)
	if err == nil {
		t.Fatal("expected context timeout error")
	}
}
