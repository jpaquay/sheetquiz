package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type r280RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r280RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r280HTTPResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR280ResolveOAuthTabsAndBatchGetEdgeCases(t *testing.T) {
	const apiBase = "https://sheets.example.invalid"

	// Quoted tab name escaping, whitespace title skip, duplicate Meta/Questions selecting first match, nil ctx.
	var gotRanges []string
	client := &http.Client{Transport: r280RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Path, "values:batchGet") {
			return r280HTTPResp(http.StatusOK, `{
				"properties":{"title":"Fallback Title"},
				"sheets":[
					{"properties":{"title":"   "}},
					{"properties":{"title":"Meta"}},
					{"properties":{"title":"meta"}},
					{"properties":{"title":"Quiz's Questions"}},
					{"properties":{"title":"Questions"}}
				]
			}`), nil
		}
		gotRanges = r.URL.Query()["ranges"]
		return r280HTTPResp(http.StatusOK, `{
			"valueRanges":[
				{"values":[["title"],["R280 OAuth Quiz"]]},
				{"values":[["type","question","option_a","option_b","correct_option"],["mcq","Q?","A","B","A"]]}
			]
		}`), nil
	})}
	spec, err := resolveOAuthTabsAndFetch(nil, client, apiBase+"/", "sheet-r280", "tok-r280")
	if err != nil {
		t.Fatalf("resolveOAuthTabsAndFetch valid: %v", err)
	}
	if spec.Title != "R280 OAuth Quiz" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if len(gotRanges) != 2 || gotRanges[0] != "'Meta'" || gotRanges[1] != "'Questions'" {
		t.Fatalf("unexpected batch ranges: %#v", gotRanges)
	}

	// Single-quote escaping and spreadsheet title fallback when no Meta tab exists.
	var gotFallbackRanges []string
	noMetaClient := &http.Client{Transport: r280RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Path, "values:batchGet") {
			return r280HTTPResp(http.StatusOK, `{
				"properties":{"title":"Book Title Fallback"},
				"sheets":[
					{"properties":{"title":"Bob's Trivia"}}
				]
			}`), nil
		}
		gotFallbackRanges = r.URL.Query()["ranges"]
		return r280HTTPResp(http.StatusOK, `{
			"valueRanges":[
				{"values":[["type","question","option_a","option_b","correct_option"],["mcq","Q1?","Yes","No","B"]]}
			]
		}`), nil
	})}
	spec, err = resolveOAuthTabsAndFetch(context.Background(), noMetaClient, apiBase, "sheet-r280-fb", "tok-r280")
	if err != nil {
		t.Fatalf("resolveOAuthTabsAndFetch fallback: %v", err)
	}
	if spec.Title != "Book Title Fallback" || len(spec.Questions) != 1 || spec.Questions[0].CorrectIndex != 1 {
		t.Fatalf("unexpected fallback spec: %+v", spec)
	}
	if len(gotFallbackRanges) != 1 || gotFallbackRanges[0] != "'Bob''s Trivia'" {
		t.Fatalf("expected escaped tab range, got %#v", gotFallbackRanges)
	}

	// Metadata errors: 401, 403, 500, invalid JSON, body > MaxCSVBytes, only Meta tab.
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr error
		wantSub string
	}{
		{"meta 401", http.StatusUnauthorized, `{}`, ErrOAuthTokenExpired, ""},
		{"meta 403", http.StatusForbidden, `{}`, ErrSheetForbidden, ""},
		{"meta 500", http.StatusInternalServerError, `{}`, nil, "rejected request"},
		{"meta bad json", http.StatusOK, `{bad`, nil, "decode spreadsheet metadata"},
		{"meta too large", http.StatusOK, strings.Repeat(" ", int(MaxCSVBytes)+2), nil, "read spreadsheet metadata"},
		{"only meta tab", http.StatusOK, `{"sheets":[{"properties":{"title":"Meta"}}]}`, nil, "ensure a 'Questions' tab exists"},
	} {
		cl := &http.Client{Transport: r280RoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return r280HTTPResp(tc.status, tc.body), nil
		})}
		_, err := resolveOAuthTabsAndFetch(context.Background(), cl, apiBase, "sheet-err", "tok")
		if err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s: err=%v, want %v", tc.name, err, tc.wantErr)
		}
		if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: err=%q missing %q", tc.name, err.Error(), tc.wantSub)
		}
	}

	// BatchGet error paths including bounds failures on Meta and Questions.
	metaTooMany := make([][]any, maxMetaCSVRows+1)
	for i := range metaTooMany {
		metaTooMany[i] = []any{"k", "v"}
	}
	metaTooManyJSON, _ := json.Marshal(map[string]any{"valueRanges": []any{map[string]any{"values": metaTooMany}, map[string]any{"values": [][]any{}}}})

	wideRow := make([]any, maxCSVColumns+1)
	for i := range wideRow {
		wideRow[i] = "x"
	}
	wideRowJSON, _ := json.Marshal(map[string]any{"valueRanges": []any{map[string]any{"values": [][]any{wideRow}}}})

	bigCell := strings.Repeat("z", maxCSVRowBytes+1)
	bigMetaCellJSON, _ := json.Marshal(map[string]any{"valueRanges": []any{map[string]any{"values": [][]any{{bigCell}}}, map[string]any{"values": [][]any{}}}})
	bigQCellJSON, _ := json.Marshal(map[string]any{"valueRanges": []any{map[string]any{"values": [][]any{{bigCell}}}}})

	for _, tc := range []struct {
		name    string
		hasMeta bool
		status  int
		body    string
		wantErr error
		wantSub string
	}{
		{"batch 401", true, http.StatusUnauthorized, `{}`, ErrOAuthTokenExpired, ""},
		{"batch 403", true, http.StatusForbidden, `{}`, ErrSheetForbidden, ""},
		{"batch 502", true, http.StatusBadGateway, `{}`, nil, "status 502"},
		{"batch bad json", true, http.StatusOK, `{bad`, nil, "decode Google Sheets API response"},
		{"batch missing range w/ meta", true, http.StatusOK, `{"valueRanges":[{"values":[]}]}`, nil, "missing Meta or Questions range"},
		{"batch missing range no meta", false, http.StatusOK, `{"valueRanges":[]}`, nil, "missing Questions range"},
		{"batch meta too many rows", true, http.StatusOK, string(metaTooManyJSON), ErrTooManyCSVRows, "parse Meta CSV"},
		{"batch q too many cols", false, http.StatusOK, string(wideRowJSON), ErrTooManyCSVColumns, "parse Questions CSV"},
		{"batch meta row too large", true, http.StatusOK, string(bigMetaCellJSON), nil, "parse Meta CSV"},
		{"batch q row too large", false, http.StatusOK, string(bigQCellJSON), nil, "parse Questions CSV"},
	} {
		cl := &http.Client{Transport: r280RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if !strings.Contains(r.URL.Path, "values:batchGet") {
				if tc.hasMeta {
					return r280HTTPResp(http.StatusOK, `{"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`), nil
				}
				return r280HTTPResp(http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`), nil
			}
			return r280HTTPResp(tc.status, tc.body), nil
		})}
		_, err := resolveOAuthTabsAndFetch(context.Background(), cl, apiBase, "sheet-batch-err", "tok")
		if err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Fatalf("%s: err=%v, want %v", tc.name, err, tc.wantErr)
		}
		if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: err=%q missing %q", tc.name, err.Error(), tc.wantSub)
		}
	}
}

func TestSheetsHardenR280TruncateForErrAndParseFlexibleFloatEdges(t *testing.T) {
	if got := truncateForErr("hello", 0); got != "hello" {
		t.Fatalf("maxRunes=0 got %q", got)
	}
	if got := truncateForErr("hello", -2); got != "hello" {
		t.Fatalf("maxRunes<0 got %q", got)
	}
	if got := truncateForErr("héllo", 5); got != "héllo" {
		t.Fatalf("exact rune count got %q", got)
	}
	if got := truncateForErr("héllo🌍!", 5); got != "héllo…" {
		t.Fatalf("truncated multibyte got %q, want %q", got, "héllo…")
	}

	validCases := []struct {
		raw  string
		want float64
	}{
		{" 1\u00a0000\u202f ", 1000},
		{"\u22123,14", -3.14},
		{"+1,234.56", 1234.56},
		{"-1.234,56", -1234.56},
		{"1,000,000", 1000000},
		{"1.234.567", 1234567},
		{"0,123", 0.123},
		{"1234,567", 1234.567},
	}
	for _, tc := range validCases {
		got, err := ParseFlexibleFloat(tc.raw)
		if err != nil {
			t.Fatalf("ParseFlexibleFloat(%q) unexpected err: %v", tc.raw, err)
		}
		if got != tc.want {
			t.Fatalf("ParseFlexibleFloat(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		" \u00a0\u202f ",
		strings.Repeat("1", maxFloatInputBytes+1),
		"1_000",
		"0x10",
		"0X1p2",
		"NaN",
		"Inf",
		"+Inf",
		"-Inf",
		"1,234,56",
		"1.234.56",
		"0.123.456",
		"1e999",
	}
	for _, raw := range invalidCases {
		if got, err := ParseFlexibleFloat(raw); err == nil {
			t.Fatalf("ParseFlexibleFloat(%q) = %v, expected error", raw, got)
		}
	}
}

func TestSheetsHardenR280ConcurrentOAuthFetchFloatAndTruncateRace(t *testing.T) {
	const apiBase = "https://sheets.example.invalid"
	client := &http.Client{Transport: r280RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.Contains(r.URL.Path, "values:batchGet") {
			return r280HTTPResp(http.StatusOK, `{"properties":{"title":"Concurrent Quiz"},"sheets":[{"properties":{"title":"Quiz's Tab"}}]}`), nil
		}
		return r280HTTPResp(http.StatusOK, `{"valueRanges":[{"values":[["type","question","option_a","option_b","correct_option"],["mcq","Q?","A","B","A"]]}]}`), nil
	})}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				spec, err := resolveOAuthTabsAndFetch(context.Background(), client, apiBase, "sheet-"+strconv.Itoa(id), "tok")
				if err != nil || spec.Title != "Concurrent Quiz" {
					t.Errorf("resolveOAuthTabsAndFetch failed: spec=%+v err=%v", spec, err)
				}
				v, err := ParseFlexibleFloat("1.234,5")
				if err != nil || v != 1234.5 {
					t.Errorf("ParseFlexibleFloat failed: v=%v err=%v", v, err)
				}
				s := truncateForErr("αβγδεζηθ", 4)
				if s != "αβγδ…" {
					t.Errorf("truncateForErr got %q", s)
				}
				_, err = ParseRows("r280", [][]string{{"title"}, {"Race"}}, [][]string{
					{"type", "question", "option_a", "option_b", "correct_option"},
					{"mcq", "2+2?", "4", "5", "A"},
				})
				if err != nil {
					t.Errorf("ParseRows failed: %v", err)
				}
			}
		}(g)
	}
	wg.Wait()
}
