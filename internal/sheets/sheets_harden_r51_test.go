package sheets

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r51RoundTripFunc func(*http.Request) (*http.Response, error)

func (f r51RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func r51OKResponse(contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR51NilContextAndClientGuards(t *testing.T) {
	const sheetID = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	const sheetURL = "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"
	const validToken = "tok-r51-offline"

	metaCSV := "title\nR51 Quiz\n"
	qCSV := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"
	batchJSON := `{"valueRanges":[{"values":[["title"],["R51 Quiz"]]},{"values":[["question","option_a","option_b","correct_option"],["Q1","A","B","A"]]}]}`
	metaJSON := `{"properties":{"title":"R51 Quiz"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`

	csvClient := &http.Client{Transport: r51RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("sheet") == "Meta" {
			return r51OKResponse("text/csv", metaCSV), nil
		}
		return r51OKResponse("text/csv", qCSV), nil
	})}

	oauthClient := &http.Client{Transport: r51RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "values:batchGet") {
			return r51OKResponse("application/json", batchJSON), nil
		}
		return r51OKResponse("application/json", metaJSON), nil
	})}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			//nolint:staticcheck // intentionally verifying nil ctx guard
			spec, err := loadFromURLWithOAuthClient(nil, sheetURL, validToken, "https://sheets.example.test", oauthClient)
			if err != nil {
				t.Errorf("loadFromURLWithOAuthClient(nil ctx): %v", err)
				return
			}
			if spec == nil || spec.Title != "R51 Quiz" || len(spec.Questions) != 1 {
				t.Errorf("unexpected oauth quiz spec: %+v", spec)
			}
		}()
		go func() {
			defer wg.Done()
			//nolint:staticcheck // intentionally verifying nil ctx guard
			spec, err := resolveOAuthTabsAndFetch(nil, oauthClient, "https://sheets.example.test", sheetID, validToken)
			if err != nil {
				t.Errorf("resolveOAuthTabsAndFetch(nil ctx): %v", err)
				return
			}
			if spec == nil || len(spec.Questions) != 1 {
				t.Errorf("unexpected resolved quiz spec: %+v", spec)
			}
		}()
		go func() {
			defer wg.Done()
			//nolint:staticcheck // intentionally verifying nil ctx guard
			body, err := fetchTabCSVBytes(nil, csvClient, "https://sheets.example.test", sheetID, "Questions")
			if err != nil {
				t.Errorf("fetchTabCSVBytes(nil ctx): %v", err)
				return
			}
			if !strings.Contains(string(body), "Q1,A,B,A") {
				t.Errorf("unexpected csv body: %q", string(body))
			}
		}()
	}
	wg.Wait()

	// Passing nil client must not panic; malformed base URL fails locally before any network dial.
	const malformedBase = "https://sheets.example.test/\x7fbad"
	if _, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, validToken, malformedBase, nil); err == nil {
		t.Fatal("expected error for malformed base URL with nil oauth client")
	}
	if _, err := resolveOAuthTabsAndFetch(context.Background(), nil, malformedBase, sheetID, validToken); err == nil {
		t.Fatal("expected error for malformed base URL with nil oauth client")
	}
	if _, err := fetchTabCSVBytes(context.Background(), nil, malformedBase, sheetID, "Meta"); err == nil {
		t.Fatal("expected error for malformed base URL with nil public client")
	}
}

func TestSheetsHardenR51ResolveOAuthTabsBlankTitlesRejected(t *testing.T) {
	const sheetID = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	client := &http.Client{Transport: r51RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r51OKResponse("application/json", `{"properties":{"title":"Empty"},"sheets":[{"properties":{"title":"   "}}]}`), nil
	})}

	_, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", sheetID, "tok-r51-offline")
	if err == nil || !strings.Contains(err.Error(), "Questions") {
		t.Fatalf("expected missing Questions tab error, got %v", err)
	}
}
