package sheets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r274RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r274RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r274JSONResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR274NormalizeImageURLUserinfoAndPortGuards(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "storage.cloud.google.com with userinfo is not rewritten",
			in:   "https://user@storage.cloud.google.com/bucket/pic.png?authuser=0",
			want: "https://user@storage.cloud.google.com/bucket/pic.png?authuser=0",
		},
		{
			name: "storage.cloud.google.com with non-443 port is not rewritten",
			in:   "http://storage.cloud.google.com:8443/bucket/pic.png?authuser=0",
			want: "http://storage.cloud.google.com:8443/bucket/pic.png?authuser=0",
		},
		{
			name: "storage.cloud.google.com explicit port 443 rewrites cleanly",
			in:   "https://storage.cloud.google.com:443/bucket/pic.png?authuser=1&v=2",
			want: "https://storage.googleapis.com/bucket/pic.png?v=2",
		},
		{
			name: "dropbox with userinfo is not rewritten",
			in:   "https://user@dropbox.com/s/id123/pic.png?dl=0",
			want: "https://user@dropbox.com/s/id123/pic.png?dl=0",
		},
		{
			name: "www.dropbox.com with non-443 port is not rewritten",
			in:   "http://www.dropbox.com:8080/scl/fi/id123/pic.png?dl=0",
			want: "http://www.dropbox.com:8080/scl/fi/id123/pic.png?dl=0",
		},
		{
			name: "dropbox explicit port 443 rewrites cleanly",
			in:   "https://www.dropbox.com:443/s/id123/pic.png?dl=0",
			want: "https://www.dropbox.com:443/s/id123/pic.png?raw=1",
		},
		{
			name: "gs scheme without object path left unchanged",
			in:   "gs://bucket-only/",
			want: "gs://bucket-only/",
		},
		{
			name: "gs scheme with empty bucket left unchanged",
			in:   "gs:///object.png",
			want: "gs:///object.png",
		},
		{
			name: "drive thumbnail preserves custom size and resourcekey",
			in:   "https://drive.google.com/thumbnail?id=abcDEF123456789&sz=w640&resourcekey=rk-test",
			want: "https://drive.google.com/thumbnail?id=abcDEF123456789&resourcekey=rk-test&sz=w640",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeImageURL(tc.in); got != tc.want {
				t.Fatalf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// ParseRows rejects image_url carrying userinfo or non-443 Dropbox scheme downgrade.
	qRows := [][]string{
		{"question", "option_a", "option_b", "correct_option", "image_url"},
		{"Sample?", "Yes", "No", "A", "https://user@dropbox.com/s/id123/pic.png?dl=0"},
	}
	if _, err := ParseRows("sheet-r274", nil, qRows); err == nil {
		t.Fatal("expected ParseRows to reject dropbox image_url with userinfo")
	}
}

func TestSheetsHardenR274OAuthBatchMissingRangeBoundsAndSafeRedirectHeaders(t *testing.T) {
	t.Run("batchGet missing second ValueRange when Meta tab exists", func(t *testing.T) {
		client := &http.Client{
			Transport: r274RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.RawQuery, "fields=") {
					return r274JSONResp(http.StatusOK, `{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`), nil
				}
				return r274JSONResp(http.StatusOK, `{"valueRanges":[{"values":[["title"],["T"]]}]}`), nil
			}),
		}
		_, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", "sheet123", "tok-r274")
		if err == nil || !strings.Contains(err.Error(), "missing Meta or Questions") {
			t.Fatalf("expected missing range error, got %v", err)
		}
	})

	t.Run("batchGet missing ValueRanges when no Meta tab exists", func(t *testing.T) {
		client := &http.Client{
			Transport: r274RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.RawQuery, "fields=") {
					return r274JSONResp(http.StatusOK, `{"properties":{"title":"OnlyQ"},"sheets":[{"properties":{"title":"Questions"}}]}`), nil
				}
				return r274JSONResp(http.StatusOK, `{"valueRanges":[]}`), nil
			}),
		}
		_, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", "sheet123", "tok-r274")
		if err == nil || !strings.Contains(err.Error(), "missing Questions range") {
			t.Fatalf("expected missing Questions range error, got %v", err)
		}
	})

	t.Run("batchGet invalid JSON and oversized metadata response", func(t *testing.T) {
		badJSONClient := &http.Client{
			Transport: r274RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.RawQuery, "fields=") {
					return r274JSONResp(http.StatusOK, `{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Questions"}}]}`), nil
				}
				return r274JSONResp(http.StatusOK, `{not-json`), nil
			}),
		}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), badJSONClient, "https://sheets.example.test", "sheet123", "tok-r274"); err == nil {
			t.Fatal("expected JSON decode error for malformed batchGet body")
		}

		oversizeMeta := bytes.Repeat([]byte("A"), MaxCSVBytes+16)
		bigMetaClient := &http.Client{
			Transport: r274RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(oversizeMeta)),
				}, nil
			}),
		}
		if _, err := resolveOAuthTabsAndFetch(context.Background(), bigMetaClient, "https://sheets.example.test", "sheet123", "tok-r274"); err == nil {
			t.Fatal("expected oversized metadata error")
		}
	})

	t.Run("NewSafeHTTPClient strips auth headers on cross-port redirect and caps at 5", func(t *testing.T) {
		c := NewSafeHTTPClient(0)
		origReq, _ := http.NewRequest(http.MethodGet, "https://public.example.test/start", nil)
		origReq.Header.Set("Authorization", "Bearer dummy-r274")
		origReq.Header.Set("Proxy-Authorization", "Basic dummy-r274")
		origReq.Header.Set("Cookie", "sid=dummy")

		nextReq, _ := http.NewRequest(http.MethodGet, "https://public.example.test:8443/next", nil)
		nextReq.Header = origReq.Header.Clone()
		if err := c.CheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
			t.Fatalf("unexpected redirect error: %v", err)
		}
		for _, hdr := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
			if got := nextReq.Header.Get(hdr); got != "" {
				t.Fatalf("expected %s stripped on cross-port redirect, got %q", hdr, got)
			}
		}

		via := make([]*http.Request, 5)
		for i := range via {
			via[i] = origReq
		}
		if err := c.CheckRedirect(nextReq, via); err == nil {
			t.Fatal("expected redirect cap error at 5 hops")
		}

		oauthClient := newSafeOAuthHTTPClient(0)
		offHost, _ := http.NewRequest(http.MethodGet, "https://evil.example.test/x", nil)
		if err := oauthClient.CheckRedirect(offHost, []*http.Request{origReq}); err == nil {
			t.Fatal("expected OAuth client to block redirect off sheets.googleapis.com")
		}
		badPort, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com:8443/x", nil)
		if err := oauthClient.CheckRedirect(badPort, []*http.Request{origReq}); err == nil {
			t.Fatal("expected OAuth client to block redirect to non-443 port")
		}
	})
}

func TestSheetsHardenR274ParseRowsAliasesToleranceAndPracticeFlags(t *testing.T) {
	t.Run("negative zero tolerance normalized and invalid multipliers rejected", func(t *testing.T) {
		qRows := [][]string{
			{"question", "type", "correct_answer", "tolerance", "points_multiplier", "essai"},
			{"Pi?", "nombre", "3,14", "-0,0", "2,5", "vrai"},
		}
		spec, err := ParseRows("sheet-r274", nil, qRows)
		if err != nil {
			t.Fatalf("unexpected ParseRows error: %v", err)
		}
		q := spec.Questions[0]
		if q.Type != QuestionTypeNumber || !q.Practice || q.Tolerance != 0 || q.PointsMultiplier != 2.5 {
			t.Fatalf("unexpected parsed question: %+v", q)
		}

		// Invalid practice flag is rejected.
		badFlag := [][]string{
			{"question", "option_a", "option_b", "correct_option", "practice"},
			{"Q?", "A", "B", "A", "maybe"},
		}
		if _, err := ParseRows("sheet-r274", nil, badFlag); err == nil {
			t.Fatal("expected invalid practice flag to fail")
		}

		for _, badMult := range []string{"0", "-1", "10.01", "NaN", "Inf"} {
			bad := [][]string{
				{"question", "option_a", "option_b", "correct_option", "points_multiplier"},
				{"Q?", "A", "B", "A", badMult},
			}
			if _, err := ParseRows("sheet-r274", nil, bad); err == nil {
				t.Errorf("expected points_multiplier=%q to fail", badMult)
			}
		}
	})

	t.Run("TODO placeholder and excess aliases rejected on open question", func(t *testing.T) {
		todoRows := [][]string{
			{"question", "type", "correct_answer"},
			{"Q?", "open", "TODO replace me"},
		}
		if _, err := ParseRows("sheet-r274", nil, todoRows); err == nil {
			t.Fatal("expected TODO placeholder correct_answer to fail")
		}

		aliases := make([]string, MaxAnswerAliases+1)
		for i := range aliases {
			aliases[i] = fmt.Sprintf("ans-%d", i)
		}
		tooManyRows := [][]string{
			{"question", "type", "correct_answer"},
			{"Q?", "texte", strings.Join(aliases, "|")},
		}
		if _, err := ParseRows("sheet-r274", nil, tooManyRows); err == nil {
			t.Fatal("expected >MaxAnswerAliases to fail")
		}
	})

	t.Run("anyMatrixToStringsBounded enforces row byte limit and formats primitives", func(t *testing.T) {
		rows, err := anyMatrixToStringsBounded([][]any{{nil, "ok", float64(42.5), true}}, 64)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := []string{"", "ok", "42.5", "true"}
		for i := range want {
			if rows[0][i] != want[i] {
				t.Fatalf("col %d = %q, want %q", i, rows[0][i], want[i])
			}
		}
		_, err = anyMatrixToStringsBounded([][]any{{"abcdef", "ghijkl"}}, 8)
		if !errors.Is(err, ErrCSVRowTooLarge) {
			t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
		}
	})
}

func TestSheetsHardenR274ConcurrentNormalizeParseAndOAuthRace(t *testing.T) {
	client := &http.Client{
		Transport: r274RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.RawQuery, "fields=") {
				return r274JSONResp(http.StatusOK, `{"properties":{"title":"Concurrent"},"sheets":[{"properties":{"title":"Questions"}}]}`), nil
			}
			return r274JSONResp(http.StatusOK, `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q1","A","B","B"]]}]}`), nil
		}),
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_ = NormalizeImageURL("https://user@dropbox.com/s/id123/img.png?dl=0")
				_ = NormalizeImageURL("https://storage.cloud.google.com:8443/b/img.png?authuser=0")
				_ = NormalizeImageURL("https://drive.google.com/thumbnail?id=abcDEF123456789&sz=w800")
				if _, err := ParseFlexibleFloat("1.234,56"); err != nil {
					t.Errorf("worker %d: ParseFlexibleFloat failed: %v", id, err)
				}
				if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.test", "sheet-r274", "tok-r274"); err != nil {
					t.Errorf("worker %d: resolveOAuthTabsAndFetch failed: %v", id, err)
				}
			}
		}(i)
	}
	wg.Wait()
}
