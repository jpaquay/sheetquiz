package sheets

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r284RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r284RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR284OAuthBatchGetOversizeAndMatrixBounds(t *testing.T) {
	const testSheetID = "sheet-r284-oauth-id-0001"
	const testToken = "tok-r284-dummy"

	t.Run("oversized batchGet response returns read error", func(t *testing.T) {
		oversized := bytes.Repeat([]byte("x"), MaxCSVBytes+32)
		client := &http.Client{
			Transport: r284RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.Path, "values:batchGet") {
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(bytes.NewReader(oversized)),
						Header:     http.Header{"Content-Type": {"application/json"}},
					}, nil
				}
				metaJSON := `{"properties":{"title":"R284 Title"},"sheets":[{"properties":{"title":"Questions"}}]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(metaJSON)),
					Header:     http.Header{"Content-Type": {"application/json"}},
				}, nil
			}),
		}

		_, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.invalid", testSheetID, testToken)
		if err == nil || !strings.Contains(err.Error(), "read Google Sheets API response") {
			t.Fatalf("got err=%v, want read Google Sheets API response error", err)
		}
	})

	t.Run("singular question tab skips blank title and falls back to spreadsheet title", func(t *testing.T) {
		var batchQuery string
		client := &http.Client{
			Transport: r284RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.Contains(req.URL.Path, "values:batchGet") {
					batchQuery = req.URL.RawQuery
					resp := `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q1?","Yes","No","A"]]}]}`
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(resp)),
						Header:     http.Header{"Content-Type": {"application/json"}},
					}, nil
				}
				metaJSON := `{"properties":{"title":"Fallback Title"},"sheets":[{"properties":{"title":"   "}},{"properties":{"title":"Other"}},{"properties":{"title":"Question"}}]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(metaJSON)),
					Header:     http.Header{"Content-Type": {"application/json"}},
				}, nil
			}),
		}

		spec, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.invalid", testSheetID, testToken)
		if err != nil {
			t.Fatalf("resolveOAuthTabsAndFetch: %v", err)
		}
		if spec.Title != "Fallback Title" || len(spec.Questions) != 1 {
			t.Fatalf("unexpected spec: title=%q questions=%d", spec.Title, len(spec.Questions))
		}
		if !strings.Contains(batchQuery, "Question") || strings.Contains(batchQuery, "Other") {
			t.Fatalf("expected singular Question tab in batchGet query, got %q", batchQuery)
		}
	})

	t.Run("anyMatrixToStringsBounded and checkMatrixBounds", func(t *testing.T) {
		type customVal struct{ N int }
		matrix := [][]any{{nil, "ok", float64(3.5), true, customVal{N: 7}}}
		got, err := anyMatrixToStringsBounded(matrix, 64)
		if err != nil {
			t.Fatalf("anyMatrixToStringsBounded: %v", err)
		}
		want := []string{"", "ok", "3.5", "true", "{7}"}
		for i, w := range want {
			if got[0][i] != w {
				t.Errorf("col %d = %q, want %q", i, got[0][i], w)
			}
		}
		// Exact byte boundary succeeds; one byte lower fails.
		exactLen := len("ok") + len("3.5") + len("true") + len("{7}")
		if _, err := anyMatrixToStringsBounded(matrix, exactLen); err != nil {
			t.Fatalf("expected exact row byte limit %d to succeed: %v", exactLen, err)
		}
		if _, err := anyMatrixToStringsBounded(matrix, exactLen-1); !errors.Is(err, ErrCSVRowTooLarge) {
			t.Fatalf("got %v, want ErrCSVRowTooLarge", err)
		}
		if err := checkMatrixBounds([][]string{{"a"}, {"b"}}, 1, 5); !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("got %v, want ErrTooManyCSVRows", err)
		}
		if err := checkMatrixBounds([][]string{{"a", "b", "c"}}, 5, 2); !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("got %v, want ErrTooManyCSVColumns", err)
		}
	})
}

func TestSheetsHardenR284FetchTabCSVBOMAuthGateAndTruncate(t *testing.T) {
	cases := []struct {
		name        string
		status      int
		contentType string
		body        string
		wantErr     error
		wantSubstr  string
	}{
		{
			name:        "repeated bom and whitespace before doctype",
			status:      http.StatusOK,
			contentType: "text/csv",
			body:        "  \xef\xbb\xbf \t \xef\xbb\xbf <!DOCTYPE html><html></html>",
			wantErr:     ErrPublicSheetAuthGate,
		},
		{
			name:        "html content type with empty body",
			status:      http.StatusOK,
			contentType: "text/html; charset=utf-8",
			body:        "",
			wantErr:     ErrPublicSheetAuthGate,
		},
		{
			name:       "non-200 status",
			status:     http.StatusForbidden,
			body:       "forbidden",
			wantSubstr: "unexpected status 403",
		},
		{
			name:        "valid csv with nil context",
			status:      http.StatusOK,
			contentType: "text/csv",
			body:        "prompt,a,b,correct_option\nQ?,1,2,A\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{
				Transport: r284RoundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: tc.status,
						Body:       io.NopCloser(strings.NewReader(tc.body)),
						Header:     http.Header{"Content-Type": {tc.contentType}},
					}, nil
				}),
			}
			var ctx context.Context
			if tc.name != "valid csv with nil context" {
				ctx = context.Background()
			}
			data, err := fetchTabCSVBytes(ctx, client, "https://sheets.example.invalid/", "sheet-r284", "Questions")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("got err=%v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantSubstr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("got err=%v, want substring %q", err, tc.wantSubstr)
				}
				return
			}
			if err != nil || string(data) != tc.body {
				t.Fatalf("got (%q, %v), want (%q, nil)", string(data), err, tc.body)
			}
		})
	}

	// truncateForErr with zero, negative, exact, and multibyte rune boundaries.
	if got := truncateForErr("hello", 0); got != "hello" {
		t.Errorf("maxRunes=0: got %q", got)
	}
	if got := truncateForErr("hello", -3); got != "hello" {
		t.Errorf("maxRunes=-3: got %q", got)
	}
	if got := truncateForErr("αβγ", 3); got != "αβγ" {
		t.Errorf("exact rune len: got %q", got)
	}
	if got := truncateForErr("αβγδ", 2); got != "αβ…" {
		t.Errorf("multibyte truncate: got %q, want %q", got, "αβ…")
	}
}

func TestSheetsHardenR284ParseRowsAliasesMultiplierAndTolerance(t *testing.T) {
	meta := [][]string{{"title", "scoring_mode"}, {"R284 Meta", "standard"}}

	// Alias trimming, TODO placement, EU comma tolerance/multiplier, negative-zero normalization.
	qRows := [][]string{
		{"type", "question", "correct_answer", "tolerance", "points_multiplier"},
		{"text", "Open text?", "  | alpha | beta |  ", "", "1,5"},
		{"text", "TODO trailing?", "real | TODO", "", "10"},
		{"number", "Num question?", "3,14", "-0,0", ""},
		{"number", "Tol question?", "10", "1,25", ""},
	}
	spec, err := ParseRows("sheet-r284-1", meta, qRows)
	if err != nil {
		t.Fatalf("ParseRows valid edge cases: %v", err)
	}
	if len(spec.Questions[0].AcceptedAnswers) != 2 || spec.Questions[0].CorrectAnswer != "alpha" || spec.Questions[0].PointsMultiplier != 1.5 {
		t.Fatalf("unexpected q0: %+v", spec.Questions[0])
	}
	if spec.Questions[1].PointsMultiplier != 10 {
		t.Fatalf("expected multiplier=10, got %v", spec.Questions[1].PointsMultiplier)
	}
	if math.Signbit(spec.Questions[2].Tolerance) || spec.Questions[2].Tolerance != 0 {
		t.Fatalf("expected +0.0 normalized tolerance, got %v", spec.Questions[2].Tolerance)
	}
	if spec.Questions[3].Tolerance != 1.25 {
		t.Fatalf("expected tolerance 1.25, got %v", spec.Questions[3].Tolerance)
	}

	// Exact MaxAnswerAliases succeeds; MaxAnswerAliases+1 fails.
	exactAliases := make([]string, MaxAnswerAliases)
	for i := range exactAliases {
		exactAliases[i] = "ans"
	}
	if _, err := ParseRows("sheet-r284-2", meta, [][]string{
		{"type", "question", "correct_answer"},
		{"text", "Max aliases?", strings.Join(exactAliases, "|")},
	}); err != nil {
		t.Fatalf("expected exact MaxAnswerAliases (%d) to succeed: %v", MaxAnswerAliases, err)
	}
	tooMany := append(exactAliases, "extra")
	if _, err := ParseRows("sheet-r284-3", meta, [][]string{
		{"type", "question", "correct_answer"},
		{"text", "Too many aliases?", strings.Join(tooMany, "|")},
	}); err == nil {
		t.Fatal("expected error when exceeding MaxAnswerAliases")
	}

	invalidRows := []struct {
		name string
		row  []string
	}{
		{"only_delimiters", []string{"text", "Q?", "  |  |  ", "", ""}},
		{"leading_todo", []string{"text", "Q?", "TODO | real", "", ""}},
		{"alias_too_long", []string{"text", "Q?", strings.Repeat("a", MaxAnswerRunes+1), "", ""}},
		{"neg_tolerance", []string{"number", "Q?", "5", "-0.1", ""}},
		{"mult_over_10", []string{"text", "Q?", "ok", "", "10.0001"}},
		{"mult_zero", []string{"text", "Q?", "ok", "", "0"}},
		{"mult_nan", []string{"text", "Q?", "ok", "", "NaN"}},
	}
	for _, tc := range invalidRows {
		t.Run(tc.name, func(t *testing.T) {
			rows := [][]string{
				{"type", "question", "correct_answer", "tolerance", "points_multiplier"},
				tc.row,
			}
			if _, err := ParseRows("sheet-r284-bad", meta, rows); err == nil {
				t.Fatalf("expected ParseRows to fail for %s", tc.name)
			}
		})
	}
}

func TestSheetsHardenR284SafeDialSIITAndBlockedIPs(t *testing.T) {
	// Zero private LAN IPs used here; only RFC 5737 test-net, documentation, CGNAT, SIIT, etc.
	blocked := []string{
		"192.0.2.1",
		"198.51.100.42",
		"203.0.113.7",
		"100.64.0.1",
		"198.18.0.1",
		"240.0.0.1",
		"2001:db8::1",
		"64:ff9b::203.0.113.1",
		"::ffff:0:203.0.113.1",
		"2002::1",
		"2001::1",
		"fc00::1",
		"fec0::1",
		"100::1",
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", raw)
		}
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%s) = false, want true", raw)
		}
	}
	if !IsBlockedIP(nil) {
		t.Error("IsBlockedIP(nil) = false, want true")
	}

	// safeDialWithDeps: nil ctx, canceled ctx, empty lookup, mixed safe+blocked, multi-IP fallback.
	publicIP1 := net.IPAddr{IP: net.ParseIP("93.184.216.34")}
	publicIP2 := net.IPAddr{IP: net.ParseIP("93.184.216.35")}
	blockedIP := net.IPAddr{IP: net.ParseIP("203.0.113.9")}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := safeDialWithDeps(canceledCtx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		t.Fatal("lookup must not run on canceled ctx")
		return nil, nil
	}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx: got %v, want context.Canceled", err)
	}

	if _, err := safeDialWithDeps(nil, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, nil
	}, nil); err == nil {
		t.Fatal("expected error for empty lookup result")
	}

	dialed := false
	if _, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{publicIP1, blockedIP}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		dialed = true
		return nil, errors.New("should not dial")
	}); err == nil || dialed {
		t.Fatalf("mixed safe+blocked must fail before dialing (err=%v, dialed=%v)", err, dialed)
	}

	var attempts []string
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	conn, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{publicIP1, publicIP2}, nil
	}, func(_ context.Context, _, addr string) (net.Conn, error) {
		attempts = append(attempts, addr)
		if len(attempts) == 1 {
			return nil, errors.New("first failed")
		}
		return c1, nil
	})
	if err != nil || conn != c1 || len(attempts) != 2 {
		t.Fatalf("fallback dial: conn=%v err=%v attempts=%v", conn, err, attempts)
	}

	// WithPracticeQuestions edge cases: nil spec, clamping, FR/EN open vs MCQ-only, immutability.
	if WithPracticeQuestions(nil, 2, "fr") != nil {
		t.Fatal("expected nil for nil spec")
	}
	base := &QuizSpec{
		Title: "MCQ Only",
		Lang:  "fr",
		Questions: []QuestionSpec{
			{Index: 0, Type: QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0},
		},
	}
	if neg := WithPracticeQuestions(base, -2, ""); len(neg.Questions) != 1 {
		t.Fatalf("negative count: got %d questions, want 1", len(neg.Questions))
	}
	clamped := WithPracticeQuestions(base, 5, "")
	if len(clamped.Questions) != 3 || !clamped.Questions[0].Practice || !clamped.Questions[1].Practice {
		t.Fatalf("clamped practice count unexpected: len=%d", len(clamped.Questions))
	}
	if clamped.Questions[1].Type != QuestionTypeMCQ || clamped.Questions[2].Index != 2 {
		t.Fatalf("expected second FR practice MCQ and renumbered base index 2, got %+v", clamped.Questions)
	}
	if base.Questions[0].Index != 0 {
		t.Fatal("WithPracticeQuestions mutated base slice index")
	}
}

func TestSheetsHardenR284ConcurrentPracticeParseAndDialRace(t *testing.T) {
	meta := [][]string{{"title"}, {"R284 Concurrent"}}
	rows := [][]string{
		{"type", "question", "correct_answer", "tolerance", "points_multiplier"},
		{"number", "Concurrent num?", "1\u202f234,50", "0,5", "1,5"},
	}
	base, err := ParseRows("sheet-r284-race", meta, rows)
	if err != nil {
		t.Fatalf("initial ParseRows: %v", err)
	}
	pubIP := net.IPAddr{IP: net.ParseIP("93.184.216.34")}
	docIP := net.ParseIP("2001:db8::1")

	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 40 {
				if _, err := ParseRows("sheet-r284-race", meta, rows); err != nil {
					t.Errorf("ParseRows goroutine %d iter %d: %v", id, i, err)
					return
				}
				lang := "en"
				if (id+i)%2 == 0 {
					lang = "fr"
				}
				_ = WithPracticeQuestions(base, (i%4)-1, lang)
				_, _ = ParseFlexibleFloat("1\u202f234,50")
				_ = IsBlockedIP(docIP)
				_, _ = safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
					return []net.IPAddr{pubIP}, nil
				}, func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("offline")
				})
			}
		}(g)
	}
	wg.Wait()
}
