package sheets

import (
	"math"
	"strings"
	"sync"
	"testing"
)

func TestSheetsHardenR69InvalidUTF8BearerAndReadBounded(t *testing.T) {
	sheetIDCases := []struct {
		name    string
		in      string
		wantErr bool
	}{
		{"valid_raw_id", "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", false},
		{"invalid_utf8_raw", "1BxiMVs0XRA5nFMdKvBd\xffBZjgmUUqptlbs74OgvE2upms", true},
		{"invalid_utf8_url_query", "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit?x=\xff", true},
		{"invalid_utf8_leading", "\xfehttps://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", true},
		{"bidi_override_in_url", "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/\u202eedit", true},
	}
	for _, tc := range sheetIDCases {
		t.Run("sheet_id_"+tc.name, func(t *testing.T) {
			_, err := ExtractSheetID(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ExtractSheetID(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			}
		})
	}

	urlCases := []struct {
		name string
		raw  string
		bad  bool
	}{
		{"valid_https", "https://example.com/img.png", false},
		{"invalid_utf8_path", "https://example.com/img\xff.png", true},
		{"invalid_utf8_query", "https://example.com/img.png?k=\xfe", true},
		{"unicode_tag_rune", "https://example.com/img\U000e0001.png", true},
		{"line_separator", "https://example.com/img\u2028.png", true},
	}
	for _, tc := range urlCases {
		t.Run("url_"+tc.name, func(t *testing.T) {
			if got := hasUnsafeURLRune(tc.raw); got != tc.bad {
				t.Fatalf("hasUnsafeURLRune(%q) = %v, want %v", tc.raw, got, tc.bad)
			}
			err := validateHTTPSURL(tc.raw, true)
			if (err != nil) != tc.bad {
				t.Fatalf("validateHTTPSURL(%q) err=%v, wantErr=%v", tc.raw, err, tc.bad)
			}
		})
	}

	tokenCases := []struct {
		name string
		tok  string
		want bool
	}{
		{"empty", "", false},
		{"valid_ascii", "sample-oauth-token.v1_23", true},
		{"space", "bad token", false},
		{"control_cr", "bad\rtoken", false},
		{"del_0x7f", "bad\x7ftoken", false},
		{"non_ascii_0x80", "bad\x80token", false},
		{"non_ascii_0xff", "bad\xfftoken", false},
		{"unicode_letter", "toké", false},
	}
	for _, tc := range tokenCases {
		t.Run("bearer_"+tc.name, func(t *testing.T) {
			if got := isValidBearerToken(tc.tok); got != tc.want {
				t.Fatalf("isValidBearerToken(%q) = %v, want %v", tc.tok, got, tc.want)
			}
		})
	}

	t.Run("readBounded_maxint64_overflow", func(t *testing.T) {
		if _, err := readBounded(strings.NewReader("abc"), math.MaxInt64); err == nil {
			t.Fatal("expected error for math.MaxInt64 read limit overflow")
		}
		if _, err := readBounded(strings.NewReader("abc"), -1); err == nil {
			t.Fatal("expected error for negative read limit")
		}
	})

	// Race check on validators.
	var wg sync.WaitGroup
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit?x=\xff")
			_ = hasUnsafeURLRune("https://example.com/a\xffb")
			_ = isValidBearerToken("abc\x80def")
			_, _ = readBounded(strings.NewReader("ok"), math.MaxInt64)
		}()
	}
	wg.Wait()
}
