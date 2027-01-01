package sheets

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type r43RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r43RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type r43ErrReadCloser struct {
	err error
}

func (e r43ErrReadCloser) Read([]byte) (int, error) { return 0, e.err }
func (e r43ErrReadCloser) Close() error             { return nil }

func r43JSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsEdgesR43FlexibleFloatRedirectAndURLHelpers(t *testing.T) {
	t.Run("parse_flexible_float_nbsp_and_dot_thousands", func(t *testing.T) {
		for _, raw := range []string{" ", " ", "    "} {
			if _, err := ParseFlexibleFloat(raw); !errors.Is(err, strconv.ErrSyntax) {
				t.Errorf("ParseFlexibleFloat(%q) err = %v, want ErrSyntax", raw, err)
			}
		}

		cases := []struct {
			raw  string
			want float64
		}{
			{"1.234.567", 1234567},
			{"-12.345.678", -12345678},
			{"1 234.5", 1234.5},
		}
		for _, tc := range cases {
			got, err := ParseFlexibleFloat(tc.raw)
			if err != nil || got != tc.want {
				t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.raw, got, err, tc.want)
			}
		}

		if _, err := ParseFlexibleFloat("12.345.67"); err == nil {
			t.Error("expected error for invalid dot thousands grouping")
		}
	})

	t.Run("safe_oauth_redirect_policy", func(t *testing.T) {
		client := newSafeOAuthHTTPClient(5 * time.Second)
		if client.CheckRedirect == nil {
			t.Fatal("expected CheckRedirect to be set")
		}
		allowedURL, _ := url.Parse("https://sheets.googleapis.com/v4/spreadsheets/abc")
		reqAllowed := &http.Request{URL: allowedURL}
		if err := client.CheckRedirect(reqAllowed, []*http.Request{reqAllowed}); err != nil {
			t.Fatalf("expected same-host HTTPS redirect to be allowed, got %v", err)
		}

		offHostURL, _ := url.Parse("https://evil.example.test/v4/spreadsheets/abc")
		if err := client.CheckRedirect(&http.Request{URL: offHostURL}, []*http.Request{reqAllowed}); err == nil {
			t.Error("expected off-host redirect to be blocked")
		}

		httpURL, _ := url.Parse("http://sheets.googleapis.com/v4/spreadsheets/abc")
		if err := client.CheckRedirect(&http.Request{URL: httpURL}, []*http.Request{reqAllowed}); err == nil {
			t.Error("expected non-HTTPS redirect to be blocked")
		}

		via := make([]*http.Request, 5)
		if err := client.CheckRedirect(reqAllowed, via); err == nil {
			t.Error("expected redirect chain >= 5 to be blocked")
		}
	})

	t.Run("normalize_drive_missing_id_and_public_ip_url", func(t *testing.T) {
		unchanged := []string{
			"https://drive.google.com/open",
			"https://drive.google.com/uc?id=bad",
			"https://drive.google.com/download",
			"https://drive.google.com/thumbnail?sz=w800",
		}
		for _, raw := range unchanged {
			if got := NormalizeImageURL(raw); got != raw {
				t.Errorf("NormalizeImageURL(%q) = %q, want unchanged", raw, got)
			}
		}

		// Public DNS IPv4 literal (not private/loopback/RFC5737 test-net).
		if err := validateHTTPSURL("https://8.8.8.8/quiz.png", true); err != nil {
			t.Errorf("validateHTTPSURL public IP failed: %v", err)
		}
	})

	t.Run("practice_questions_french_mcq_branch", func(t *testing.T) {
		qs := PracticeQuestionsForLang("fr", 2, false)
		if len(qs) != 2 {
			t.Fatalf("got %d practice questions, want 2", len(qs))
		}
		if qs[1].Type != QuestionTypeMCQ || !qs[1].Practice || qs[1].CorrectIndex != 1 {
			t.Fatalf("unexpected second FR practice question: %+v", qs[1])
		}
	})
}

func TestSheetsEdgesR43OAuthLoaderAndResolveErrorPaths(t *testing.T) {
	sheetID := strings.Repeat("R", 25)
	sheetURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"
	transportErr := errors.New("offline sheets transport error")
	readErr := errors.New("offline sheets body read error")
	const validToken = "ya29.valid-test-token-r43"

	t.Run("load_from_url_bad_api_base", func(t *testing.T) {
		client := &http.Client{Transport: r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		})}
		if _, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, validToken, "https://sheets.example.test/bad", client); err == nil {
			t.Error("expected request creation error for malformed apiBaseURL")
		}
	})

	t.Run("resolve_tabs_bad_api_base_and_meta_transport_err", func(t *testing.T) {
		client := &http.Client{Transport: r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, transportErr
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test/bad", sheetID, validToken); err == nil {
			t.Error("expected request creation error for malformed base URL")
		}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", sheetID, validToken); !errors.Is(err, transportErr) {
			t.Errorf("got %v, want %v", err, transportErr)
		}
	})

	t.Run("resolve_tabs_batch_transport_and_read_errors", func(t *testing.T) {
		metaJSON := `{"properties":{"title":"Quiz R43"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`

		batchErrClient := &http.Client{Transport: r43RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "values:batchGet") {
				return nil, transportErr
			}
			return r43JSONResponse(http.StatusOK, metaJSON), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), batchErrClient, "https://sheets.example.test", sheetID, validToken); !errors.Is(err, transportErr) {
			t.Errorf("batch transport err got %v, want %v", err, transportErr)
		}

		readErrClient := &http.Client{Transport: r43RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "values:batchGet") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       r43ErrReadCloser{err: readErr},
				}, nil
			}
			return r43JSONResponse(http.StatusOK, metaJSON), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), readErrClient, "https://sheets.example.test", sheetID, validToken); !errors.Is(err, readErr) {
			t.Errorf("batch read err got %v, want %v", err, readErr)
		}
	})

	t.Run("resolve_tabs_meta_row_overflow_error", func(t *testing.T) {
		metaJSON := `{"properties":{"title":"Quiz R43"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`
		huge := strings.Repeat("A", maxCSVRowBytes+64)
		batchJSON := `{"valueRanges":[{"values":[["title","` + huge + `"]]},{"values":[["prompt","type"]]}]}`
		client := &http.Client{Transport: r43RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "values:batchGet") {
				return r43JSONResponse(http.StatusOK, batchJSON), nil
			}
			return r43JSONResponse(http.StatusOK, metaJSON), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", sheetID, validToken); err == nil {
			t.Error("expected row byte limit error from parse Meta CSV")
		}
	})

	t.Run("resolve_tabs_questions_row_overflow_error", func(t *testing.T) {
		metaJSON := `{"properties":{"title":"Quiz R43"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`
		huge := strings.Repeat("B", maxCSVRowBytes+64)
		batchJSON := `{"valueRanges":[{"values":[["title","ok"]]},{"values":[["prompt","` + huge + `"]]}]}`
		client := &http.Client{Transport: r43RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "values:batchGet") {
				return r43JSONResponse(http.StatusOK, batchJSON), nil
			}
			return r43JSONResponse(http.StatusOK, metaJSON), nil
		})}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", sheetID, validToken); err == nil {
			t.Error("expected row byte limit error from parse Questions CSV")
		}
	})
}

func TestSheetsEdgesR43ConcurrentRace(t *testing.T) {
	client := newSafeOAuthHTTPClient(5 * time.Second)
	allowedURL, _ := url.Parse("https://sheets.googleapis.com/v4/spreadsheets/xyz")
	reqAllowed := &http.Request{URL: allowedURL}
	sheetID := strings.Repeat("Q", 25)
	metaErr := errors.New("offline meta error")
	offlineClient := &http.Client{Transport: r43RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, metaErr
	})}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if v, err := ParseFlexibleFloat("1.234.567"); err != nil || v != 1234567 {
					t.Errorf("ParseFlexibleFloat failed: %v %v", v, err)
				}
			} else {
				if _, err := ParseFlexibleFloat(" "); !errors.Is(err, strconv.ErrSyntax) {
					t.Errorf("expected ErrSyntax for narrow NBSP, got %v", err)
				}
			}
			if got := NormalizeImageURL("https://drive.google.com/open"); got != "https://drive.google.com/open" {
				t.Errorf("NormalizeImageURL changed missing-id URL: %q", got)
			}
			if err := validateHTTPSURL("https://8.8.8.8/quiz.png", true); err != nil {
				t.Errorf("validateHTTPSURL public IP error: %v", err)
			}
			if err := client.CheckRedirect(reqAllowed, []*http.Request{reqAllowed}); err != nil {
				t.Errorf("CheckRedirect unexpected error: %v", err)
			}
			if _, err := resolveOAuthTabsAndFetch(context.Background(), offlineClient, "https://sheets.example.test", sheetID, "ya29.tok-r43"); !errors.Is(err, metaErr) {
				t.Errorf("resolveOAuthTabsAndFetch got %v, want %v", err, metaErr)
			}
		}(i)
	}
	wg.Wait()
}
