package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

type r273SheetRT func(*http.Request) (*http.Response, error)

func (f r273SheetRT) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r273SheetResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR273ResolveOAuthTabsQuotesAndFallbackErrors(t *testing.T) {
	t.Parallel()

	sheetURL := "https://sheets.google.com:443/spreadsheets/u/2/d/12345678901234567890/edit"

	t.Run("mixed-case meta and singular question tab with spaces and apostrophe", func(t *testing.T) {
		var sawMeta, sawBatch bool
		var batchRanges []string
		client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
				return r273SheetResp(http.StatusBadRequest, `{"error":{"message":"Unable to parse range"}}`), nil
			case strings.Contains(r.URL.RawQuery, "fields=properties.title"):
				sawMeta = true
				return r273SheetResp(http.StatusOK, `{
					"properties":{"title":"Fallback Title"},
					"sheets":[
						{"properties":{"title":"  "}},
						{"properties":{"title":"mEtA"}},
						{"properties":{"title":"Question"}}
					]
				}`), nil
			default:
				sawBatch = true
				batchRanges = r.URL.Query()["ranges"]
				return r273SheetResp(http.StatusOK, `{
					"valueRanges":[
						{"values":[["title","scoring_mode"],["Tab Quiz","speed"]]},
						{"values":[["question","option_a","option_b","correct_option"],["1+1?","2","3","A"]]}
					]
				}`), nil
			}
		})}
		spec, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://sheets.example.test", client)
		if err != nil {
			t.Fatalf("loadFromURLWithOAuthClient: %v", err)
		}
		if !sawMeta || !sawBatch || len(batchRanges) != 2 || batchRanges[0] != "'mEtA'" || batchRanges[1] != "'Question'" {
			t.Fatalf("unexpected fallback flow: sawMeta=%v sawBatch=%v ranges=%#v", sawMeta, sawBatch, batchRanges)
		}
		if spec.Title != "Tab Quiz" || len(spec.Questions) != 1 {
			t.Fatalf("unexpected spec: %#v", spec)
		}
	})

	t.Run("no Meta tab uses spreadsheet title and first non-meta tab", func(t *testing.T) {
		var batchRanges []string
		client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
				return r273SheetResp(http.StatusBadRequest, `bad range`), nil
			case strings.Contains(r.URL.RawQuery, "fields=properties.title"):
				return r273SheetResp(http.StatusOK, `{
					"properties":{"title":"Owner's Deck"},
					"sheets":[{"properties":{"title":"Round's 1"}}]
				}`), nil
			default:
				batchRanges = r.URL.Query()["ranges"]
				return r273SheetResp(http.StatusOK, `{
					"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q1","x","y","B"]]}]
				}`), nil
			}
		})}
		spec, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://sheets.example.test", client)
		if err != nil {
			t.Fatalf("loadFromURLWithOAuthClient: %v", err)
		}
		if len(batchRanges) != 1 || batchRanges[0] != "'Round''s 1'" {
			t.Fatalf("unexpected quoted tab range: %#v", batchRanges)
		}
		if spec.Title != "Owner's Deck" || len(spec.Questions) != 1 {
			t.Fatalf("unexpected spec: %#v", spec)
		}
	})

	t.Run("meta-only spreadsheet without Questions tab returns error", func(t *testing.T) {
		client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.RawQuery, "ranges=Meta") {
				return r273SheetResp(http.StatusBadRequest, `bad range`), nil
			}
			return r273SheetResp(http.StatusOK, `{"sheets":[{"properties":{"title":"Meta"}}]}`), nil
		})}
		_, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://sheets.example.test", client)
		if err == nil || !strings.Contains(err.Error(), "Questions") {
			t.Fatalf("expected missing Questions tab error, got %v", err)
		}
	})

	t.Run("failed_precondition skips metadata lookup and returns xlsx guidance", func(t *testing.T) {
		var calls atomic.Int32
		client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return r273SheetResp(http.StatusBadRequest, `{"error":{"status":"FAILED_PRECONDITION"}}`), nil
		})}
		_, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://sheets.example.test", client)
		if err == nil || !strings.Contains(err.Error(), ".xlsx") || calls.Load() != 1 {
			t.Fatalf("expected single call with .xlsx guidance, calls=%d err=%v", calls.Load(), err)
		}
	})

	t.Run("fallback batchGet status mapping 401 403 and 500", func(t *testing.T) {
		cases := []struct {
			status  int
			wantErr error
		}{
			{http.StatusUnauthorized, ErrOAuthTokenExpired},
			{http.StatusForbidden, ErrSheetForbidden},
			{http.StatusInternalServerError, nil},
		}
		for _, tc := range cases {
			client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
					return r273SheetResp(http.StatusBadRequest, `bad range`), nil
				case strings.Contains(r.URL.RawQuery, "fields=properties.title"):
					return r273SheetResp(http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`), nil
				default:
					return r273SheetResp(tc.status, `{}`), nil
				}
			})}
			_, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://sheets.example.test", client)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("status=%d expected %v, got %v", tc.status, tc.wantErr, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), strconv.Itoa(tc.status)) {
				t.Fatalf("status=%d expected status error, got %v", tc.status, err)
			}
		}
	})

	t.Run("resolveOAuthTabsAndFetch handles invalid apiBaseURL cleanly", func(t *testing.T) {
		client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
			return r273SheetResp(http.StatusOK, `{}`), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://bad\x7f.example.test", "12345678901234567890", "tok"); err == nil {
			t.Fatal("expected error for control char in apiBaseURL")
		}
	})
}

func TestSheetsHardenR273ParseFlexibleFloatTruncateAndExtractID(t *testing.T) {
	t.Parallel()

	t.Run("ParseFlexibleFloat covers EU US NBSP narrow-space and rejections", func(t *testing.T) {
		valid := []struct {
			raw  string
			want float64
		}{
			{"1\u202f234,56", 1234.56},
			{"1\u00a0000", 1000},
			{"\u22123,14", -3.14},
			{"0,123", 0.123},
			{"1,234.56", 1234.56},
			{"1.234,56", 1234.56},
			{"1.000.000", 1000000},
			{"+42", 42},
		}
		for _, tc := range valid {
			got, err := ParseFlexibleFloat(tc.raw)
			if err != nil || math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("ParseFlexibleFloat(%q) = %v, %v; want %v", tc.raw, got, err, tc.want)
			}
		}

		invalid := []string{
			"",
			"\u00a0\u202f ",
			"1_000",
			"0x1p2",
			"0X10",
			"NaN",
			"Inf",
			"-Inf",
			strings.Repeat("9", maxFloatInputBytes+1),
		}
		for _, raw := range invalid {
			if _, err := ParseFlexibleFloat(raw); err == nil {
				t.Fatalf("expected error for ParseFlexibleFloat(%q)", raw)
			}
		}
	})

	t.Run("truncateForErr respects rune boundaries and non-positive limits", func(t *testing.T) {
		if got := truncateForErr("abcdef", 0); got != "abcdef" {
			t.Fatalf("maxRunes=0 changed string: %q", got)
		}
		if got := truncateForErr("héllo", 5); got != "héllo" {
			t.Fatalf("exact boundary should not truncate: %q", got)
		}
		got := truncateForErr("héllo🎉world", 6)
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || utf8.RuneCountInString(got) != 7 {
			t.Fatalf("unexpected truncated rune output: %q", got)
		}
	})

	t.Run("ExtractSheetID rejects unsafe format runes bad ports and invalid UTF-8", func(t *testing.T) {
		good, err := ExtractSheetID("https://docs.google.com./spreadsheets/u/1/d/12345678901234567890/edit")
		if err != nil || good != "12345678901234567890" {
			t.Fatalf("expected trailing-dot host accepted, got %q err=%v", good, err)
		}
		bad := []string{
			"https://docs.google.com:8443/spreadsheets/d/12345678901234567890/edit",
			"https://user:pass@docs.google.com/spreadsheets/d/12345678901234567890/edit",
			"https://docs.google.com/spreadsheets/d/12345678901234567890\u202e/edit",
			string([]byte{0xff, 0xfe}),
		}
		for _, in := range bad {
			if _, err := ExtractSheetID(in); err == nil {
				t.Fatalf("expected error for %q", in)
			}
		}
	})
}

func TestSheetsHardenR273ConcurrentOAuthParseAndFloatRace(t *testing.T) {
	t.Parallel()

	sheetURL := "https://docs.google.com/spreadsheets/d/12345678901234567890/edit"
	batchPayload, _ := json.Marshal(map[string]any{
		"valueRanges": []map[string]any{
			{"values": [][]any{{"title"}, {"Race Quiz"}}},
			{"values": [][]any{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "1", "2", "A"}}},
		},
	})
	client := &http.Client{Transport: r273SheetRT(func(r *http.Request) (*http.Response, error) {
		return r273SheetResp(http.StatusOK, string(batchPayload)), nil
	})}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-race-tok", "https://sheets.example.test", client); err != nil {
					t.Errorf("loadFromURLWithOAuthClient: %v", err)
				}
				if _, err := ParseFlexibleFloat("1\u202f234,56"); err != nil {
					t.Errorf("ParseFlexibleFloat: %v", err)
				}
				_ = truncateForErr("multibyte-é-🎉-"+strconv.Itoa(id), 10)
			}
		}(g)
	}
	wg.Wait()
}
