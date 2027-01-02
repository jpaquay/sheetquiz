package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestSheetsHardenR251FlexibleFloatNarrowNBSPAndEdgeFormats(t *testing.T) {
	// Narrow no-break space (\u202f) is not stripped by strings.TrimSpace in Go,
	// so it exercises the post-ReplaceAll empty-body guard.
	emptyAfterStrip := []string{
		"\u202f",
		"\u202f\u202f",
		" \u202f \u00a0 ",
		"+\u202f",
		"-\u202f",
		"+",
		"-",
		"0x1p2",
		"1_000",
		strings.Repeat("1", maxFloatInputBytes+1),
	}
	for _, in := range emptyAfterStrip {
		if got, err := ParseFlexibleFloat(in); !errors.Is(err, strconvErrSyntax()) {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want syntax error", in, got, err)
		}
	}

	valid := []struct {
		in   string
		want float64
	}{
		{"\u202f1\u202f234,5\u202f", 1234.5},
		{"\u00a0-2,50\u00a0", -2.5},
		{"+9,0", 9},
		{"1.000.000", 1000000},
		{"1,000,000.25", 1000000.25},
	}
	for _, tc := range valid {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}

	if got := truncateForErr("héllo", 0); got != "héllo" {
		t.Fatalf("truncateForErr maxRunes=0 got %q", got)
	}
	if got := truncateForErr("héllo", 5); got != "héllo" {
		t.Fatalf("truncateForErr exact boundary got %q", got)
	}
	if got := truncateForErr("héllo", 3); got != "hél…" {
		t.Fatalf("truncateForErr multi-byte got %q", got)
	}
	if got := truncateForErr("αβγδε", 2); got != "αβ…" {
		t.Fatalf("truncateForErr greek got %q", got)
	}
}

func strconvErrSyntax() error {
	_, err := ParseFlexibleFloat("")
	return err
}

func TestSheetsHardenR251OAuthBatchAndCSVBoundaries(t *testing.T) {
	sheetID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"

	t.Run("OAuth batchGet status and matrix error edges", func(t *testing.T) {
		cases := []struct {
			name        string
			batchStatus int
			batchBody   string
			metaTab     string
			wantErr     string
			wantTarget  error
		}{
			{
				name:        "401 token expired",
				batchStatus: http.StatusUnauthorized,
				batchBody:   `{}`,
				metaTab:     "Meta",
				wantTarget:  ErrOAuthTokenExpired,
			},
			{
				name:        "403 forbidden",
				batchStatus: http.StatusForbidden,
				batchBody:   `{}`,
				metaTab:     "Meta",
				wantTarget:  ErrSheetForbidden,
			},
			{
				name:        "500 server error",
				batchStatus: http.StatusInternalServerError,
				batchBody:   `{}`,
				metaTab:     "Meta",
				wantErr:     "status 500",
			},
			{
				name:        "missing second range",
				batchStatus: http.StatusOK,
				batchBody:   `{"valueRanges":[{"values":[["title"],["Q"]]}]}`,
				metaTab:     "Meta",
				wantErr:     "missing Meta or Questions range",
			},
			{
				name:        "invalid batch json",
				batchStatus: http.StatusOK,
				batchBody:   `{invalid`,
				metaTab:     "Meta",
				wantErr:     "decode Google Sheets API response",
			},
			{
				name:        "meta row exceeds byte cap",
				batchStatus: http.StatusOK,
				batchBody:   fmt.Sprintf(`{"valueRanges":[{"values":[["%s"]]},{"values":[["question"],["q"]]}]}`, strings.Repeat("m", maxCSVRowBytes+1)),
				metaTab:     "Meta",
				wantErr:     "parse Meta CSV",
			},
			{
				name:        "questions row exceeds byte cap",
				batchStatus: http.StatusOK,
				batchBody:   fmt.Sprintf(`{"valueRanges":[{"values":[["title"],["T"]]},{"values":[["%s"]]}]}`, strings.Repeat("q", maxCSVRowBytes+1)),
				metaTab:     "Meta",
				wantErr:     "parse Questions CSV",
			},
		}

		for _, tc := range cases {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					if !strings.Contains(r.URL.Path, "values:batchGet") {
						meta := map[string]any{
							"sheets": []map[string]any{
								{"properties": map[string]any{"title": tc.metaTab}},
								{"properties": map[string]any{"title": "Questions'251"}},
							},
						}
						_ = json.NewEncoder(w).Encode(meta)
						return
					}
					if !strings.Contains(r.URL.RawQuery, "Questions%27%27251") {
						t.Errorf("expected single-quote escaping in range query, got %s", r.URL.RawQuery)
					}
					w.WriteHeader(tc.batchStatus)
					_, _ = w.Write([]byte(tc.batchBody))
				}))
				defer srv.Close()

				_, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, sheetID, "valid-tok-251")
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if tc.wantTarget != nil && !errors.Is(err, tc.wantTarget) {
					t.Fatalf("expected %v, got %v", tc.wantTarget, err)
				}
				if tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
				}
			})
		}
	})

	t.Run("ParseRows MCQ resolution sanitizeSheetText and flags", func(t *testing.T) {
		meta := [][]string{
			{"title", "scoring_mode", "default_time_sec", "lang", "practice"},
			{"R251\u200b Title", "speed", "20", "fr", "yes"},
		}
		questions := [][]string{
			{"question", "type", "correct_option", "option_a", "option_b", "option_c"},
			{"By letter?", "mcq", "c", "One", "Two", "Three"},
			{"By text?", "mcq", "two", "One", "Two", "Three"},
			{"By index?", "mcq", "1", "One", "Two", "Three"},
		}
		spec, err := ParseRows(sheetID, meta, questions)
		if err != nil {
			t.Fatalf("ParseRows: %v", err)
		}
		if spec.Title != "R251 Title" {
			t.Fatalf("expected Cf rune stripped from title, got %q", spec.Title)
		}
		if len(spec.Questions) != 3 {
			t.Fatalf("expected 3 questions, got %d", len(spec.Questions))
		}
		if spec.Questions[0].CorrectIndex != 2 || spec.Questions[1].CorrectIndex != 1 || spec.Questions[2].CorrectIndex != 0 {
			t.Fatalf("unexpected MCQ indices: %d, %d, %d",
				spec.Questions[0].CorrectIndex,
				spec.Questions[1].CorrectIndex,
				spec.Questions[2].CorrectIndex,
			)
		}

		// readCSVRecords max row boundary.
		var buf bytes.Buffer
		buf.WriteString("h1\n")
		for i := 0; i < 3; i++ {
			buf.WriteString("r\n")
		}
		if _, err := readCSVRecords(buf.Bytes(), 3); err == nil {
			t.Fatal("expected readCSVRecords error when exceeding maxRows")
		}
		if recs, err := readCSVRecords(buf.Bytes(), 4); err != nil || len(recs) != 4 {
			t.Fatalf("expected 4 records at exact maxRows boundary, got len=%d err=%v", len(recs), err)
		}

		if got, err := parsePracticeFlag("non"); err != nil || got {
			t.Fatalf("parsePracticeFlag(non) = (%v, %v)", got, err)
		}
		if got, err := parsePracticeFlag("ja"); err != nil || !got {
			t.Fatalf("parsePracticeFlag(ja) = (%v, %v)", got, err)
		}
		if _, err := parsePracticeFlag("off"); err == nil {
			t.Fatal("expected error for invalid practice flag \"off\"")
		}
		if _, err := parsePracticeFlag("maybe"); err == nil {
			t.Fatal("expected error for invalid practice flag \"maybe\"")
		}
		if lang, err := NormalizeQuizLang("EN-US"); err != nil || lang != "en" {
			t.Fatalf("NormalizeQuizLang(EN-US) = (%q, %v)", lang, err)
		}
	})
}

func TestSheetsHardenR251SafeDialURLValidationAndRace(t *testing.T) {
	t.Run("safeDialWithDeps blocks private and reserved IPs and pins resolved literal", func(t *testing.T) {
		var dialed string
		lookup := func(_ context.Context, _ string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("100.64.0.1")},
				{IP: net.ParseIP("127.0.0.1")},
			}, nil
		}
		dial := func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = addr
			return nil, errors.New("should not dial")
		}
		if _, err := safeDialWithDeps(context.Background(), "tcp", "blocked.example.test:443", lookup, dial); err == nil {
			t.Fatal("expected blocked IP error")
		}
		if dialed != "" {
			t.Fatalf("dialer must not be invoked for blocked IPs, got %q", dialed)
		}

		lookupPublic := func(_ context.Context, _ string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
		}
		dialCapture := func(_ context.Context, _, addr string) (net.Conn, error) {
			dialed = addr
			c1, c2 := net.Pipe()
			_ = c2.Close()
			return c1, nil
		}
		conn, err := safeDialWithDeps(context.Background(), "tcp", "public.example.test:443", lookupPublic, dialCapture)
		if err != nil {
			t.Fatalf("safeDialWithDeps public IP: %v", err)
		}
		_ = conn.Close()
		if dialed != "93.184.216.34:443" {
			t.Fatalf("expected pinned resolved IP dial, got %q", dialed)
		}

		// Verify NormalizeImageURL normalization and validateHTTPSURL rejection of unsafe inputs.
		if got := NormalizeImageURL(`=IMAGE("gs://demo-bucket/pic.png")`); got != "https://storage.googleapis.com/demo-bucket/pic.png" {
			t.Errorf("NormalizeImageURL gs IMAGE formula = %q", got)
		}
		badImgs := []string{
			"javascript:alert(1)",
			"data:image/png;base64,AA==",
			"http://cdn.example.test/a.png",
			"https://user:pass@cdn.example.test/a.png",
			"https://cdn.example.test/a\u200b.png",
			"https://0x7f000001/a.png",
		}
		for _, raw := range badImgs {
			if err := validateHTTPSURL(NormalizeImageURL(raw), true); err == nil {
				t.Errorf("validateHTTPSURL(NormalizeImageURL(%q), true) expected error", raw)
			}
		}
		if got := NormalizeImageURL("https://cdn.example.test/img.png"); got != "https://cdn.example.test/img.png" {
			t.Fatalf("unexpected valid image URL: %q", got)
		}
	})

	t.Run("concurrent race across pure helpers", func(t *testing.T) {
		const metaCSV = "title,scoring_mode,default_time_sec\nRace Quiz,speed,15\n"
		const qCSV = "question,type,correct_option,option_a,option_b\nQ1?,mcq,A,Yes,No\n"
		const sheetURL = "https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789/edit"

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					spec, err := ParseCSV("race-sheet", strings.NewReader(metaCSV), strings.NewReader(qCSV))
					if err != nil {
						t.Errorf("ParseCSV failed: %v", err)
						return
					}
					_ = WithPracticeQuestions(spec, id%3, "en")
					_ = DemoQuizForLang("en")
					if _, err := ExtractSheetID(sheetURL); err != nil {
						t.Errorf("ExtractSheetID failed: %v", err)
					}
					if _, err := ParseFlexibleFloat("1\u202f234,50"); err != nil {
						t.Errorf("ParseFlexibleFloat failed: %v", err)
					}
					if got := NormalizeImageURL("https://cdn.example.test/pic.png"); got == "" {
						t.Errorf("NormalizeImageURL returned empty for valid URL")
					}
				}
			}(i)
		}
		wg.Wait()
	})
}
