package sheets

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSheetsHardenR267OAuthTabFallbackMixedTypesAndQuoteEscaping(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz"
	const sheetURL = "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	t.Run("SingleQuoteTabNoMetaAndMixedCellTypes", func(t *testing.T) {
		var sawQuotedRange atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range: Meta"}}`))
			case strings.Contains(r.URL.RawQuery, "fields=properties.title"):
				_, _ = w.Write([]byte(`{"properties":{"title":"Fallback Title R267"},"sheets":[{"properties":{"title":"   "}},{"properties":{"title":"Host's Questions"}}]}`))
			case strings.Contains(r.URL.Path, "values:batchGet"):
				if strings.Contains(r.URL.Query().Get("ranges"), "'Host''s Questions'") {
					sawQuotedRange.Store(true)
				}
				_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["question","type","option_a","option_b","correct_option","correct_answer","tolerance","practice"],["Numeric Q","number",null,null,null,12.5,0.5,false],["Bool Q","mcq","true","false","A",null,null,true]]}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		spec, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "r267-test-oauth-tok", srv.URL)
		if err != nil {
			t.Fatalf("LoadFromURLWithOAuthAndBase failed: %v", err)
		}
		if !sawQuotedRange.Load() {
			t.Fatalf("expected escaped single-quote range parameter in fallback batchGet")
		}
		if spec.Title != "Fallback Title R267" {
			t.Fatalf("Title=%q, want %q", spec.Title, "Fallback Title R267")
		}
		if len(spec.Questions) != 2 {
			t.Fatalf("len(Questions)=%d, want 2", len(spec.Questions))
		}
		if spec.Questions[0].CorrectAnswer != "12.5" || spec.Questions[0].Tolerance != 0.5 || spec.Questions[0].Practice {
			t.Fatalf("unexpected Q0: %+v", spec.Questions[0])
		}
		if !spec.Questions[1].Practice || spec.Questions[1].Options[0] != "true" {
			t.Fatalf("unexpected Q1: %+v", spec.Questions[1])
		}
	})

	t.Run("FallbackErrorPaths", func(t *testing.T) {
		cases := []struct {
			name       string
			metaStatus int
			metaBody   string
			batchCode  int
			batchBody  string
			wantErr    error
			wantSubstr string
		}{
			{
				name:       "meta401",
				metaStatus: http.StatusUnauthorized,
				wantErr:    ErrOAuthTokenExpired,
			},
			{
				name:       "meta403",
				metaStatus: http.StatusForbidden,
				wantErr:    ErrSheetForbidden,
			},
			{
				name:       "onlyWhitespaceTabs",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"   "}}]}`,
				wantSubstr: "ensure a 'Questions' tab exists",
			},
			{
				name:       "batch401",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"QuizTab"}}]}`,
				batchCode:  http.StatusUnauthorized,
				wantErr:    ErrOAuthTokenExpired,
			},
			{
				name:       "batch403",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"QuizTab"}}]}`,
				batchCode:  http.StatusForbidden,
				wantErr:    ErrSheetForbidden,
			},
			{
				name:       "batch500",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"QuizTab"}}]}`,
				batchCode:  http.StatusInternalServerError,
				wantSubstr: "status 500",
			},
			{
				name:       "missingMetaRange",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`,
				batchCode:  http.StatusOK,
				batchBody:  `{"valueRanges":[{"values":[["title"],["OnlyOne"]]}]}`,
				wantSubstr: "missing Meta or Questions range",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch {
					case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":{"message":"unable to parse range"}}`))
					case strings.Contains(r.URL.RawQuery, "fields=properties.title"):
						w.WriteHeader(tc.metaStatus)
						_, _ = w.Write([]byte(tc.metaBody))
					default:
						w.WriteHeader(tc.batchCode)
						_, _ = w.Write([]byte(tc.batchBody))
					}
				}))
				defer srv.Close()

				_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "r267-test-oauth-tok", srv.URL)
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v, want %v", err, tc.wantErr)
				}
				if tc.wantSubstr != "" && !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("err=%q, want substring %q", err.Error(), tc.wantSubstr)
				}
			})
		}
	})
}

func TestSheetsHardenR267ParseRowsFlexibleFloatAndSafeRedirectEdges(t *testing.T) {
	// Duplicate header keeps first column; UTF-8 BOM stripped on header.
	spec, err := ParseRows("sheet-r267",
		[][]string{
			{"\ufefftitle", "title"},
			{"First Title", "Shadow Title"},
		},
		[][]string{
			{"\ufeffquestion", "question", "type", "correct_answer", "tolerance"},
			{"What is 42?", "Shadow Q", "number", "| | 42 | |", "-0.0"},
		},
	)
	if err != nil {
		t.Fatalf("ParseRows failed: %v", err)
	}
	if spec.Title != "First Title" || spec.Questions[0].Prompt != "What is 42?" {
		t.Fatalf("duplicate header overrode first column: title=%q prompt=%q", spec.Title, spec.Questions[0].Prompt)
	}
	if len(spec.Questions[0].AcceptedAnswers) != 1 || spec.Questions[0].AcceptedAnswers[0] != "42" {
		t.Fatalf("unexpected AcceptedAnswers: %v", spec.Questions[0].AcceptedAnswers)
	}
	if spec.Questions[0].Tolerance != 0 || math.Signbit(spec.Questions[0].Tolerance) {
		t.Fatalf("expected +0.0 tolerance, got %v (signbit=%v)", spec.Questions[0].Tolerance, math.Signbit(spec.Questions[0].Tolerance))
	}

	// TODO placeholder and > MaxAnswerAliases rejected.
	if _, err := ParseRows("sheet-r267", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Open?", "text", "todo fill later"},
	}); err == nil {
		t.Fatalf("expected error for TODO correct_answer")
	}
	aliases := make([]string, MaxAnswerAliases+1)
	for i := range aliases {
		aliases[i] = fmt.Sprintf("ans%d", i)
	}
	if _, err := ParseRows("sheet-r267", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Open?", "text", strings.Join(aliases, "|")},
	}); err == nil {
		t.Fatalf("expected error when exceeding MaxAnswerAliases")
	}

	// ParseFlexibleFloat edge cases.
	goodFloats := map[string]float64{
		"\u22121\u202f234,50": -1234.5,
		"0,123":               0.123,
		"1.234.567":           1234567,
		"+1,000.25":           1000.25,
	}
	for in, want := range goodFloats {
		got, err := ParseFlexibleFloat(in)
		if err != nil || got != want {
			t.Fatalf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", in, got, err, want)
		}
	}
	badFloats := []string{
		"1.234.56",
		"1,234,56",
		"1_000",
		"0x1p2",
		"NaN",
		"Inf",
		strings.Repeat("9", maxFloatInputBytes+1),
	}
	for _, in := range badFloats {
		if _, err := ParseFlexibleFloat(in); err == nil {
			t.Fatalf("ParseFlexibleFloat(%q) expected error", in)
		}
	}

	// ExtractSheetID port, /u/1/, trailing dot, and Unicode Tags block checks.
	if _, err := ExtractSheetID("https://docs.google.com:8443/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUv/edit"); err == nil {
		t.Fatalf("expected non-443 port rejected")
	}
	if id, err := ExtractSheetID("https://sheets.google.com.:443/spreadsheets/u/1/d/1AbCdEfGhIjKlMnOpQrStUv/edit"); err != nil || id != "1AbCdEfGhIjKlMnOpQrStUv" {
		t.Fatalf("unexpected ExtractSheetID result: id=%q err=%v", id, err)
	}
	if _, err := ExtractSheetID("1AbCdEfGhIjKlMnOpQrStUv\U000e0041"); err == nil {
		t.Fatalf("expected Unicode Tags rune rejected")
	}

	// Safe HTTP client redirect header stripping on port change vs preservation on default :443.
	pubClient := NewSafeHTTPClient(5 * time.Second)
	mkReq := func(raw string, hdr bool) *http.Request {
		u, _ := url.Parse(raw)
		req := &http.Request{URL: u, Header: make(http.Header)}
		if hdr {
			req.Header.Set("Authorization", "Bearer r267-dummy")
			req.Header.Set("Proxy-Authorization", "Basic r267-dummy")
			req.Header.Set("Cookie", "sid=r267")
		}
		return req
	}
	samePortReq := mkReq("https://example.test:443/next", true)
	if err := pubClient.CheckRedirect(samePortReq, []*http.Request{mkReq("https://example.test/start", true)}); err != nil {
		t.Fatalf("same host :443 redirect failed: %v", err)
	}
	if samePortReq.Header.Get("Authorization") == "" || samePortReq.Header.Get("Cookie") == "" {
		t.Fatalf("expected auth headers preserved on same host :443 redirect")
	}
	diffPortReq := mkReq("https://example.test:8443/next", true)
	if err := pubClient.CheckRedirect(diffPortReq, []*http.Request{mkReq("https://example.test/start", true)}); err != nil {
		t.Fatalf("same host :8443 redirect failed: %v", err)
	}
	if diffPortReq.Header.Get("Authorization") != "" || diffPortReq.Header.Get("Proxy-Authorization") != "" || diffPortReq.Header.Get("Cookie") != "" {
		t.Fatalf("expected sensitive headers stripped on port change redirect")
	}

	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	if err := oauthClient.CheckRedirect(mkReq("https://sheets.googleapis.com:8443/v4/x", false), []*http.Request{mkReq("https://sheets.googleapis.com/v4/a", false)}); err == nil {
		t.Fatalf("expected OAuth redirect to :8443 blocked")
	}
	if err := oauthClient.CheckRedirect(mkReq("https://sheets.googleapis.com:443/v4/x", false), []*http.Request{mkReq("https://sheets.googleapis.com/v4/a", false)}); err != nil {
		t.Fatalf("expected OAuth redirect to :443 allowed, got %v", err)
	}

	// safeDialWithDeps blocks entire lookup if any IP is blocked, falls back across safe IPs, and respects ctx.
	var dialed []string
	_, err = safeDialWithDeps(
		context.Background(),
		"tcp",
		"mix.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("198.51.100.1")},
			}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			return nil, errors.New("should not dial")
		},
	)
	if err == nil || len(dialed) != 0 {
		t.Fatalf("expected blocked mixed resolution without dialing, err=%v dialed=%v", err, dialed)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	dialCount := 0
	conn, err := safeDialWithDeps(
		context.Background(),
		"tcp",
		"safe.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("93.184.216.35")},
			}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialCount++
			if dialCount == 1 {
				return nil, errors.New("first safe IP unreachable")
			}
			return c1, nil
		},
	)
	if err != nil || conn != c1 || dialCount != 2 {
		t.Fatalf("expected fallback to second safe IP, conn=%v err=%v dialCount=%d", conn, err, dialCount)
	}

	ctx, cancel := context.WithCancel(context.Background())
	dialCount = 0
	_, err = safeDialWithDeps(
		ctx,
		"tcp",
		"cancel.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("93.184.216.35")},
			}, nil
		},
		func(_ context.Context, _ string, _ string) (net.Conn, error) {
			dialCount++
			cancel()
			return nil, errors.New("first failed")
		},
	)
	if !errors.Is(err, context.Canceled) || dialCount != 1 {
		t.Fatalf("expected context.Canceled after first dial, err=%v dialCount=%d", err, dialCount)
	}
}

func TestSheetsHardenR267ConcurrentParseOAuthAndSafeDialRace(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz"
	const sheetURL = "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"],["Concurrent R267"]]},{"values":[["question","option_a","option_b","correct_option"],["Q","A","B","A"]]}]}`))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 5 {
				case 0:
					_, _ = ParseFlexibleFloat("\u22121\u202f234,50")
				case 1:
					_ = NormalizeImageURL("=IMAGE(\"https://storage.googleapis.com/bucket/img.png\")")
				case 2:
					_, _ = ExtractSheetID(sheetURL)
				case 3:
					_, _ = ParseRows(sheetID, nil, [][]string{
						{"question", "option_a", "option_b", "correct_option"},
						{"Q?", "A", "B", "B"},
					})
				case 4:
					if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "r267-test-oauth-tok", srv.URL); err != nil {
						t.Errorf("concurrent OAuth load failed: %v", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
