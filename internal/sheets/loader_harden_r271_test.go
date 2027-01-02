package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

type r271SheetRTFunc func(*http.Request) (*http.Response, error)

func (f r271SheetRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r271JSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR271OAuthBadBaseURLAndTabQuoteEdges(t *testing.T) {
	// Control char in apiBaseURL must fail cleanly during request creation.
	_, err := resolveOAuthTabsAndFetch(nil, nil, "https://sheets.example.test/\x7fbad", "sheet-1", "tok-1")
	if err == nil {
		t.Fatal("expected error for control-character apiBaseURL")
	}

	// Duplicate/case-insensitive Meta & Questions tabs pick the first non-empty match and quote single quotes.
	var batchURL string
	client := &http.Client{Transport: r271SheetRTFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "values:batchGet") {
			batchURL = req.URL.RawQuery
			payload := map[string]any{
				"valueRanges": []map[string]any{
					{"values": [][]any{{"title"}, {"R271 Quiz"}}},
					{"values": [][]any{
						{"type", "question", "option_a", "option_b", "correct_option"},
						{"mcq", "Q1", "Opt1", "Opt2", "A"},
					}},
				},
			}
			b, _ := json.Marshal(payload)
			return r271JSONResp(http.StatusOK, string(b)), nil
		}
		meta := map[string]any{
			"properties": map[string]any{"title": "Fallback Title"},
			"sheets": []map[string]any{
				{"properties": map[string]any{"title": "   "}},
				{"properties": map[string]any{"title": "META"}},
				{"properties": map[string]any{"title": "meta"}},
				{"properties": map[string]any{"title": "questions"}},
				{"properties": map[string]any{"title": "Questions"}},
			},
		}
		b, _ := json.Marshal(meta)
		return r271JSONResp(http.StatusOK, string(b)), nil
	})}
	spec, err := resolveOAuthTabsAndFetch(nil, client, "https://sheets.example.test/", "sheet-r271", "tok-r271")
	if err != nil {
		t.Fatalf("unexpected resolveOAuthTabsAndFetch error: %v", err)
	}
	if spec.Title != "R271 Quiz" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: title=%q q=%d", spec.Title, len(spec.Questions))
	}
	if !strings.Contains(batchURL, "ranges=%27META%27") || !strings.Contains(batchURL, "ranges=%27questions%27") {
		t.Fatalf("expected first META/questions tabs in batchGet query, got %q", batchURL)
	}

	// Single quote in fallback tab name must be doubled per A1 notation.
	if got := quoteSheetRange("Q's & 'A's"); got != "'Q''s & ''A''s'" {
		t.Fatalf("quoteSheetRange mismatch: got %q", got)
	}

	// Only Meta tab (no Questions or fallback tab) must fail cleanly.
	onlyMetaClient := &http.Client{Transport: r271SheetRTFunc(func(req *http.Request) (*http.Response, error) {
		return r271JSONResp(http.StatusOK, `{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"  "}}]}`), nil
	})}
	if _, err := resolveOAuthTabsAndFetch(context.Background(), onlyMetaClient, "https://sheets.example.test", "s2", "tok"); err == nil {
		t.Fatal("expected error when no Questions tab or fallback tab exists")
	}

	// BatchGet 401/403/500 map to expected sentinel/error handling.
	for _, tc := range []struct {
		status  int
		wantErr error
	}{
		{http.StatusUnauthorized, ErrOAuthTokenExpired},
		{http.StatusForbidden, ErrSheetForbidden},
	} {
		statusClient := &http.Client{Transport: r271SheetRTFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "values:batchGet") {
				return r271JSONResp(tc.status, `{}`), nil
			}
			return r271JSONResp(http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), statusClient, "https://sheets.example.test", "s3", "tok"); !errors.Is(err, tc.wantErr) {
			t.Errorf("batchGet %d: got err %v, want %v", tc.status, err, tc.wantErr)
		}
	}
}

func TestSheetsHardenR271ParseFlexibleFloatAndTruncateEdges(t *testing.T) {
	valid := []struct {
		in   string
		want float64
	}{
		{"1,234.56", 1234.56},
		{"1.234,56", 1234.56},
		{"1\u202f234,56", 1234.56},
		{"\u22121\u00a0234,56", -1234.56},
		{"1.234.567", 1234567},
		{"1,234,567", 1234567},
		{"0,123", 0.123},
		{"+3,5", 3.5},
		{"-0,0", 0},
	}
	for _, tc := range valid {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil {
			t.Errorf("ParseFlexibleFloat(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		" \t\u00a0\u202f ",
		"\u2212",
		"1_000",
		"0x1p2",
		"0X10",
		"NaN",
		"Inf",
		"-Inf",
		"1e309",
		"1,234,56",
		"1.234.56",
		"1\t234",
		strings.Repeat("9", maxFloatInputBytes+1),
	}
	for _, in := range invalid {
		if got, err := ParseFlexibleFloat(in); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, expected error", in, got)
		}
	}

	// truncateForErr UTF-8 rune boundaries and non-positive maxRunes.
	if got := truncateForErr("héllo", 0); got != "héllo" {
		t.Errorf("maxRunes=0: got %q", got)
	}
	if got := truncateForErr("héllo", -3); got != "héllo" {
		t.Errorf("maxRunes=-3: got %q", got)
	}
	if got := truncateForErr("héllo", 5); got != "héllo" {
		t.Errorf("exact rune count: got %q", got)
	}
	got := truncateForErr("héllo🎉world", 6)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != 7 {
		t.Errorf("truncated multibyte string unexpected: %q", got)
	}
}

func TestSheetsHardenR271OAuthMatrixBoundsAndTypeCoercion(t *testing.T) {
	rows, err := anyMatrixToStringsBounded([][]any{
		{nil, "text", float64(42.5), true, map[string]int{"k": 1}},
	}, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rows[0][0] != "" || rows[0][1] != "text" || rows[0][2] != "42.5" || rows[0][3] != "true" || rows[0][4] == "" {
		t.Fatalf("unexpected coerced row: %#v", rows[0])
	}
	if _, err := anyMatrixToStringsBounded([][]any{{"abcdef", "ghij"}}, 8); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}
	if err := checkMatrixBounds([][]string{{"a"}, {"b"}, {"c"}}, 2, 10); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows, got %v", err)
	}
	if err := checkMatrixBounds([][]string{{"a", "b", "c"}}, 10, 2); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("expected ErrTooManyCSVColumns, got %v", err)
	}
}

func TestSheetsHardenR271ConcurrentOAuthParseAndFloatRace(t *testing.T) {
	var okCount atomic.Int64
	client := &http.Client{Transport: r271SheetRTFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "values:batchGet") {
			return r271JSONResp(http.StatusOK, `{"valueRanges":[{"values":[["type","question","option_a","option_b","correct_option"],["mcq","Q1","A","B","A"]]}]}`), nil
		}
		return r271JSONResp(http.StatusOK, `{"properties":{"title":"Concurrent R271"},"sheets":[{"properties":{"title":"Questions"}}]}`), nil
	})}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				if _, err := ParseFlexibleFloat("1\u202f234,56"); err != nil {
					t.Errorf("ParseFlexibleFloat error: %v", err)
				}
				_ = truncateForErr("αβγδεζηθ", (i+j)%6)
				if j%5 == 0 {
					spec, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", "sheet-r271", "tok-r271")
					if err != nil {
						t.Errorf("resolveOAuthTabsAndFetch error: %v", err)
						continue
					}
					if spec.Title == "Concurrent R271" {
						okCount.Add(1)
					}
				}
			}
		}()
	}
	wg.Wait()
	if got := okCount.Load(); got != 40 {
		t.Fatalf("expected 40 successful concurrent OAuth loads, got %d", got)
	}
}
