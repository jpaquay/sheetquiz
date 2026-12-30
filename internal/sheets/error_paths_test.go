package sheets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type failingReader struct {
	err error
}

func (f failingReader) Read([]byte) (int, error) {
	return 0, f.err
}

func TestParseCSVReaderErrorsAndOversizeBoundaries(t *testing.T) {
	boom := errors.New("boom read error")
	validQ := strings.NewReader("question,option_a,option_b,correct_option\nQ1,A,B,A\n")

	if _, err := ParseCSV("id-1", failingReader{err: boom}, validQ); err == nil || !errors.Is(err, boom) {
		t.Fatalf("expected wrapped meta reader error, got %v", err)
	}
	if _, err := ParseCSV("id-1", strings.NewReader(""), failingReader{err: boom}); err == nil || !errors.Is(err, boom) {
		t.Fatalf("expected wrapped questions reader error, got %v", err)
	}

	// Oversized Meta and Questions CSV (> MaxCSVBytes).
	oversized := bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
	if _, err := ParseCSV("id-1", oversized, strings.NewReader("")); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge for meta CSV, got %v", err)
	}
	oversized = bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
	if _, err := ParseCSV("id-1", strings.NewReader(""), oversized); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge for questions CSV, got %v", err)
	}

	// Malformed CSV quoting in Meta and Questions.
	if _, err := ParseCSV("id-1", strings.NewReader("\"unclosed"), strings.NewReader("")); err == nil || !strings.Contains(err.Error(), "parse Meta CSV") {
		t.Fatalf("expected parse Meta CSV error, got %v", err)
	}
	if _, err := ParseCSV("id-1", strings.NewReader(""), strings.NewReader("\"unclosed")); err == nil || !strings.Contains(err.Error(), "parse Questions CSV") {
		t.Fatalf("expected parse Questions CSV error, got %v", err)
	}
}

func TestParseRowsMetaAndQuestionBoundaries(t *testing.T) {
	baseQ := [][]string{
		{"question", "option_a", "option_b", "correct_option"},
		{"What is 2+2?", "3", "4", "B"},
	}

	t.Run("meta title exceeds MaxTitleRunes", func(t *testing.T) {
		meta := [][]string{{"title"}, {strings.Repeat("x", MaxTitleRunes+1)}}
		if _, err := ParseRows("s1", meta, baseQ); err == nil || !strings.Contains(err.Error(), "Meta title exceeds") {
			t.Fatalf("expected Meta title limit error, got %v", err)
		}
	})

	t.Run("meta default_time_sec bounds", func(t *testing.T) {
		for _, bad := range []string{"4", "301", "abc", "-10"} {
			meta := [][]string{{"default_time_sec"}, {bad}}
			if _, err := ParseRows("s1", meta, baseQ); err == nil || !strings.Contains(err.Error(), "default_time_sec") {
				t.Fatalf("default_time_sec=%q: expected error, got %v", bad, err)
			}
		}
		metaMin := [][]string{{"default_time_sec", "scoring_mode"}, {"5", "vitesse"}}
		spec, err := ParseRows("s1", metaMin, baseQ)
		if err != nil {
			t.Fatalf("expected valid min boundary, got %v", err)
		}
		if spec.DefaultTimeSec != 5 || spec.ScoringMode != "speed" {
			t.Fatalf("got default_time=%d scoring=%q, want 5/speed", spec.DefaultTimeSec, spec.ScoringMode)
		}
	})

	t.Run("meta scoring_mode invalid", func(t *testing.T) {
		meta := [][]string{{"scoring_mode"}, {"turbo"}}
		if _, err := ParseRows("s1", meta, baseQ); err == nil || !strings.Contains(err.Error(), "scoring_mode") {
			t.Fatalf("expected scoring_mode error, got %v", err)
		}
	})

	t.Run("meta webhook_url rejected", func(t *testing.T) {
		meta := [][]string{{"webhook_url"}, {"http://127.0.0.1/hook"}}
		if _, err := ParseRows("s1", meta, baseQ); err == nil || !strings.Contains(err.Error(), "webhook_url") {
			t.Fatalf("expected webhook_url error, got %v", err)
		}
	})

	t.Run("meta language invalid", func(t *testing.T) {
		meta := [][]string{{"language"}, {"zz"}}
		if _, err := ParseRows("s1", meta, baseQ); err == nil {
			t.Fatal("expected invalid language error")
		}
	})

	t.Run("empty questions rows and blank rows only", func(t *testing.T) {
		if _, err := ParseRows("s1", nil, nil); err == nil {
			t.Fatal("expected error for nil qRows")
		}
		if _, err := ParseRows("s1", nil, [][]string{{"question", "correct_option"}}); err == nil {
			t.Fatal("expected error for header-only qRows")
		}
		blankOnly := [][]string{
			{"question", "option_a", "option_b", "correct_option"},
			{"", "A", "B", "A"},
			{"   ", "C", "D", "C"},
		}
		if _, err := ParseRows("s1", nil, blankOnly); err == nil || !strings.Contains(err.Error(), "no valid questions parsed") {
			t.Fatalf("expected no valid questions parsed error, got %v", err)
		}
	})

	t.Run("missing required columns", func(t *testing.T) {
		if _, err := ParseRows("s1", nil, [][]string{{"prompt", "correct_option"}, {"Q?", "A"}}); err == nil || !strings.Contains(err.Error(), "question") {
			t.Fatalf("expected missing question column error, got %v", err)
		}
		if _, err := ParseRows("s1", nil, [][]string{{"question", "option_a"}, {"Q?", "A"}}); err == nil || !strings.Contains(err.Error(), "correct_option") {
			t.Fatalf("expected missing correct_option/correct_answer column error, got %v", err)
		}
	})

	t.Run("exceeds MaxQuestions", func(t *testing.T) {
		rows := make([][]string, 0, MaxQuestions+2)
		rows = append(rows, []string{"question", "option_a", "option_b", "correct_option"})
		for i := 0; i < MaxQuestions+1; i++ {
			rows = append(rows, []string{fmt.Sprintf("Q%d", i+1), "A", "B", "A"})
		}
		if _, err := ParseRows("s1", nil, rows); err == nil || !strings.Contains(err.Error(), "maximum") {
			t.Fatalf("expected MaxQuestions error, got %v", err)
		}
	})

	t.Run("field rune limits and invalid attributes", func(t *testing.T) {
		cases := []struct {
			name    string
			headers []string
			row     []string
			wantErr string
		}{
			{
				name:    "prompt too long",
				headers: []string{"question", "option_a", "option_b", "correct_option"},
				row:     []string{strings.Repeat("p", MaxPromptRunes+1), "A", "B", "A"},
				wantErr: "question prompt exceeds",
			},
			{
				name:    "option too long",
				headers: []string{"question", "option_a", "option_b", "correct_option"},
				row:     []string{"Q?", strings.Repeat("o", MaxOptionRunes+1), "B", "A"},
				wantErr: "option_a exceeds",
			},
			{
				name:    "invalid time_sec",
				headers: []string{"question", "option_a", "option_b", "correct_option", "time_sec"},
				row:     []string{"Q?", "A", "B", "A", "301"},
				wantErr: "time_sec",
			},
			{
				name:    "invalid image_url",
				headers: []string{"question", "option_a", "option_b", "correct_option", "image_url"},
				row:     []string{"Q?", "A", "B", "A", "javascript:alert(1)"},
				wantErr: "image_url",
			},
			{
				name:    "image_alt too long",
				headers: []string{"question", "option_a", "option_b", "correct_option", "image_alt"},
				row:     []string{"Q?", "A", "B", "A", strings.Repeat("a", MaxImageAltRunes+1)},
				wantErr: "image_alt exceeds",
			},
			{
				name:    "explanation too long",
				headers: []string{"question", "option_a", "option_b", "correct_option", "explanation"},
				row:     []string{"Q?", "A", "B", "A", strings.Repeat("e", MaxExplanationRunes+1)},
				wantErr: "explanation exceeds",
			},
			{
				name:    "invalid points_multiplier zero",
				headers: []string{"question", "option_a", "option_b", "correct_option", "points_multiplier"},
				row:     []string{"Q?", "A", "B", "A", "0"},
				wantErr: "points_multiplier",
			},
			{
				name:    "invalid points_multiplier above 10",
				headers: []string{"question", "option_a", "option_b", "correct_option", "points_multiplier"},
				row:     []string{"Q?", "A", "B", "A", "10.5"},
				wantErr: "points_multiplier",
			},
			{
				name:    "invalid practice flag via essai alias",
				headers: []string{"question", "option_a", "option_b", "correct_option", "essai"},
				row:     []string{"Q?", "A", "B", "A", "maybe"},
				wantErr: "practice",
			},
			{
				name:    "mcq fewer than 2 options",
				headers: []string{"question", "type", "option_a", "correct_option"},
				row:     []string{"Q?", "mcq", "OnlyOne", "A"},
				wantErr: "at least 2 options",
			},
			{
				name:    "mcq unresolvable correct_option",
				headers: []string{"question", "option_a", "option_b", "correct_option"},
				row:     []string{"Q?", "Alpha", "Beta", "Z"},
				wantErr: "invalid correct_option",
			},
			{
				name:    "open text missing correct_answer",
				headers: []string{"question", "type", "correct_answer"},
				row:     []string{"Q?", "text", "TODO fill me"},
				wantErr: "missing correct_answer",
			},
			{
				name:    "open text pipe-only correct_answer",
				headers: []string{"question", "type", "correct_answer"},
				row:     []string{"Q?", "text", " | | "},
				wantErr: "missing correct_answer",
			},
			{
				name:    "open answer alias exceeds MaxAnswerRunes",
				headers: []string{"question", "type", "correct_answer"},
				row:     []string{"Q?", "text", "ok|" + strings.Repeat("a", MaxAnswerRunes+1)},
				wantErr: "correct_answer alias exceeds",
			},
			{
				name:    "number question non-numeric answer",
				headers: []string{"question", "type", "correct_answer"},
				row:     []string{"Q?", "number", "forty-two"},
				wantErr: "not numeric",
			},
			{
				name:    "number question negative tolerance",
				headers: []string{"question", "type", "correct_answer", "tolerance"},
				row:     []string{"Q?", "number", "42", "-0.5"},
				wantErr: "invalid tolerance",
			},
			{
				name:    "unsupported question type",
				headers: []string{"question", "type", "correct_answer"},
				row:     []string{"Q?", "audio_clip", "yes"},
				wantErr: "unsupported question type",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := ParseRows("s1", nil, [][]string{tc.headers, tc.row})
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
				}
			})
		}
	})
}

func TestLoadFromURLAndFetchTabCSVErrors(t *testing.T) {
	sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

	t.Run("meta ok questions 404 propagates", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("sheet") == "Meta" {
				_, _ = w.Write([]byte("title\nTest\n"))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		_, err := LoadFromURLWithBase(context.Background(), sheetID, srv.URL)
		if err == nil || !strings.Contains(err.Error(), "fetch Questions tab") {
			t.Fatalf("expected fetch Questions tab error, got %v", err)
		}
	})

	t.Run("fetchTabCSVBytes invalid baseURL", func(t *testing.T) {
		_, err := fetchTabCSVBytes(context.Background(), &http.Client{Timeout: time.Second}, "://bad-url", sheetID, "Meta")
		if err == nil {
			t.Fatal("expected request build error for invalid base URL")
		}
	})

	t.Run("fetchTabCSVBytes oversized body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = io.Copy(w, bytes.NewReader(bytes.Repeat([]byte("x"), MaxCSVBytes+1)))
		}))
		defer srv.Close()

		_, err := fetchTabCSVBytes(context.Background(), srv.Client(), srv.URL, sheetID, "Meta")
		if !errors.Is(err, ErrCSVTooLarge) {
			t.Fatalf("expected ErrCSVTooLarge, got %v", err)
		}
	})

	t.Run("fetchTabCSVBytes html auth gate via body prefix", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("   <!DOCTYPE html><html>sign in</html>"))
		}))
		defer srv.Close()

		_, err := fetchTabCSVBytes(context.Background(), srv.Client(), srv.URL, sheetID, "Meta")
		if !errors.Is(err, ErrPublicSheetAuthGate) {
			t.Fatalf("expected ErrPublicSheetAuthGate, got %v", err)
		}
	})
}

func TestOAuthErrorsAndResolveTabsErrorPaths(t *testing.T) {
	sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

	t.Run("invalid bearer tokens rejected before network", func(t *testing.T) {
		for _, tok := range []string{"", "   ", "has space", "has\x01ctrl", "has\x7fdel"} {
			_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, tok, "http://127.0.0.1:1")
			if !errors.Is(err, ErrOAuthTokenExpired) {
				t.Fatalf("token %q: expected ErrOAuthTokenExpired, got %v", tok, err)
			}
		}
	})

	t.Run("bad request non-native drive file error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION","message":"This operation is not supported for this document"}}`))
		}))
		defer srv.Close()

		_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
		if err == nil || !strings.Contains(err.Error(), "not a native Google Sheet") {
			t.Fatalf("expected non-native sheet error, got %v", err)
		}
	})

	t.Run("batchGet HTTP 500 and missing range", func(t *testing.T) {
		srv500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv500.Close()
		if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv500.URL); err == nil || !strings.Contains(err.Error(), "status 500") {
			t.Fatalf("expected status 500 error, got %v", err)
		}

		srvShort := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"valueRanges":[{"range":"Meta","values":[["title"],["T"]]}]}`))
		}))
		defer srvShort.Close()
		if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srvShort.URL); err == nil || !strings.Contains(err.Error(), "missing Meta or Questions") {
			t.Fatalf("expected missing range error, got %v", err)
		}
	})

	t.Run("resolveOAuthTabsAndFetch metadata and batch error matrix", func(t *testing.T) {
		tests := []struct {
			name        string
			metaStatus  int
			metaBody    string
			batchStatus int
			batchBody   string
			wantSubstr  string
		}{
			{
				name:       "meta 401",
				metaStatus: http.StatusUnauthorized,
				wantSubstr: ErrOAuthTokenExpired.Error(),
			},
			{
				name:       "meta 403",
				metaStatus: http.StatusForbidden,
				wantSubstr: ErrSheetForbidden.Error(),
			},
			{
				name:       "meta 500",
				metaStatus: http.StatusInternalServerError,
				wantSubstr: "ensure 'Meta' and 'Questions' tabs exist",
			},
			{
				name:       "meta malformed json",
				metaStatus: http.StatusOK,
				metaBody:   `{bad`,
				wantSubstr: "decode spreadsheet metadata",
			},
			{
				name:       "meta only blank tab names",
				metaStatus: http.StatusOK,
				metaBody:   `{"sheets":[{"properties":{"title":"   "}}]}`,
				wantSubstr: "ensure a 'Questions' tab exists",
			},
			{
				name:        "batch 401",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"Question"}}]}`,
				batchStatus: http.StatusUnauthorized,
				wantSubstr:  ErrOAuthTokenExpired.Error(),
			},
			{
				name:        "batch 403",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"Question"}}]}`,
				batchStatus: http.StatusForbidden,
				wantSubstr:  ErrSheetForbidden.Error(),
			},
			{
				name:        "batch 502",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"Question"}}]}`,
				batchStatus: http.StatusBadGateway,
				wantSubstr:  "status 502",
			},
			{
				name:        "batch malformed json",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"Question"}}]}`,
				batchStatus: http.StatusOK,
				batchBody:   `{bad`,
				wantSubstr:  "decode Google Sheets API response",
			},
			{
				name:        "batch missing questions range without meta",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"CustomTab"}}]}`,
				batchStatus: http.StatusOK,
				batchBody:   `{"valueRanges":[]}`,
				wantSubstr:  "missing Questions range",
			},
			{
				name:        "batch missing one range when meta tab present",
				metaStatus:  http.StatusOK,
				metaBody:    `{"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`,
				batchStatus: http.StatusOK,
				batchBody:   `{"valueRanges":[{"values":[["title"],["T"]]}]}`,
				wantSubstr:  "missing Meta or Questions range",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if strings.Contains(r.URL.Path, "values:batchGet") {
						if r.URL.Query().Get("ranges") == "Meta" {
							w.WriteHeader(http.StatusBadRequest)
							_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range"}}`))
							return
						}
						w.WriteHeader(tc.batchStatus)
						_, _ = w.Write([]byte(tc.batchBody))
						return
					}
					w.WriteHeader(tc.metaStatus)
					_, _ = w.Write([]byte(tc.metaBody))
				}))
				defer srv.Close()

				_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
				if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
					t.Fatalf("got err=%v, want substring %q", err, tc.wantSubstr)
				}
			})
		}
	})

	t.Run("resolveOAuthTabsAndFetch uses spreadsheet title when Meta absent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if r.URL.Query().Get("ranges") == "Meta" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q1","Yes","No","A"]]}]}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"properties":{"title":"Fallback Title"},"sheets":[{"properties":{"title":"Quiz Tab"}}]}`))
		}))
		defer srv.Close()

		spec, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if spec.Title != "Fallback Title" || len(spec.Questions) != 1 {
			t.Fatalf("got title=%q questions=%d, want Fallback Title / 1", spec.Title, len(spec.Questions))
		}
	})
}

func TestHelpersURLValidationFlexibleFloatAndPractice(t *testing.T) {
	// ParseFlexibleFloat NaN/Inf/empty/EU-US.
	for _, bad := range []string{"", "   ", "NaN", "Inf", "-Inf", "+Inf", "abc"} {
		if _, err := ParseFlexibleFloat(bad); err == nil {
			t.Fatalf("ParseFlexibleFloat(%q): expected error", bad)
		}
	}
	if v, err := ParseFlexibleFloat("1.234,56"); err != nil || v != 1234.56 {
		t.Fatalf("ParseFlexibleFloat EU got %v, %v", v, err)
	}
	if v, err := ParseFlexibleFloat("1,234.56"); err != nil || v != 1234.56 {
		t.Fatalf("ParseFlexibleFloat US got %v, %v", v, err)
	}
	if v, err := ParseFlexibleFloat("1\u00a0000"); err != nil || v != 1000 {
		t.Fatalf("ParseFlexibleFloat NBSP got %v, %v", v, err)
	}

	// PracticeQuestionsForLang bounds and FR open-question variant.
	if got := PracticeQuestionsForLang("en", 0, false); got != nil {
		t.Fatalf("expected nil for count=0, got %v", got)
	}
	if got := PracticeQuestionsForLang("fr", 5, true); len(got) != 2 || got[1].Type != QuestionTypeNumber {
		t.Fatalf("expected 2 FR practice questions with numeric second, got %+v", got)
	}

	// validateHTTPSURL & isObfuscatedNumericHost edge cases.
	if err := validateHTTPSURL("https://user:pass@example.com/a", true); err == nil {
		t.Fatal("expected userinfo rejection")
	}
	if err := validateHTTPSURL("ftp://example.com/a", false); err == nil {
		t.Fatal("expected non-http(s) rejection")
	}
	if err := validateHTTPSURL("http://example.com/a", false); err != nil {
		t.Fatalf("expected http allowed when requireHTTPS=false, got %v", err)
	}
	if err := validateHTTPSURL("https://[fe80::1%25eth0]/a", true); err == nil {
		t.Fatal("expected zone-id IPv6 rejection")
	}
	if isObfuscatedNumericHost("") || isObfuscatedNumericHost("127..0.1") {
		t.Fatal("expected empty and double-dot hosts not to be obfuscated numeric")
	}

	// NormalizeImageURL gs:// without object and signed storage.cloud.google.com.
	if got := NormalizeImageURL("gs://bucket-only"); got != "gs://bucket-only" {
		t.Fatalf("got %q, want unchanged gs://bucket-only", got)
	}
	signedCloud := "https://storage.cloud.google.com/b/o.png?X-Goog-Signature=abc"
	if got := NormalizeImageURL(signedCloud); got != signedCloud {
		t.Fatalf("signed storage.cloud.google.com altered: %q", got)
	}

	// indexHeaders caps at 256 columns.
	wide := make([]string, 270)
	for i := range wide {
		wide[i] = fmt.Sprintf("col_%d", i)
	}
	idx := indexHeaders(wide)
	if len(idx) != 256 {
		t.Fatalf("expected indexHeaders cap at 256, got %d", len(idx))
	}
}

func TestParseRowsHardenedBoundsAndOAuthRowLimit(t *testing.T) {
	baseQ := [][]string{
		{"question", "option_a", "option_b", "correct_option"},
		{"Q?", "A", "B", "A"},
	}

	t.Run("ParseRows enforces maxMetaCSVRows and maxQuestionsCSVRows", func(t *testing.T) {
		metaTooMany := make([][]string, maxMetaCSVRows+1)
		for i := range metaTooMany {
			metaTooMany[i] = []string{"title", "x"}
		}
		if _, err := ParseRows("s1", metaTooMany, baseQ); !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("expected ErrTooManyCSVRows for metaRows, got %v", err)
		}

		qTooMany := make([][]string, maxQuestionsCSVRows+1)
		qTooMany[0] = []string{"question", "option_a", "option_b", "correct_option"}
		for i := 1; i < len(qTooMany); i++ {
			qTooMany[i] = []string{"", "A", "B", "A"}
		}
		if _, err := ParseRows("s1", nil, qTooMany); !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("expected ErrTooManyCSVRows for qRows, got %v", err)
		}
	})

	t.Run("MaxAnswerAliases boundary ignores empty segments", func(t *testing.T) {
		exact := make([]string, MaxAnswerAliases)
		for i := range exact {
			exact[i] = fmt.Sprintf("ans%d", i)
		}
		withEmpties := "||" + strings.Join(exact, "|") + "||"
		spec, err := ParseRows("s1", nil, [][]string{
			{"type", "question", "correct_answer"},
			{"text", "Many aliases?", withEmpties},
		})
		if err != nil {
			t.Fatalf("expected exactly %d non-empty aliases to pass, got %v", MaxAnswerAliases, err)
		}
		if len(spec.Questions[0].AcceptedAnswers) != MaxAnswerAliases {
			t.Fatalf("accepted aliases = %d, want %d", len(spec.Questions[0].AcceptedAnswers), MaxAnswerAliases)
		}

		tooMany := strings.Join(append(exact, "extra"), "|")
		if _, err := ParseRows("s1", nil, [][]string{
			{"type", "question", "correct_answer"},
			{"text", "Too many aliases?", tooMany},
		}); err == nil || !strings.Contains(err.Error(), "aliases") {
			t.Fatalf("expected alias cap error, got %v", err)
		}
	})

	t.Run("MaxURLLength boundary on webhook_url and image_url", func(t *testing.T) {
		prefix := "https://example.com/"
		exactURL := prefix + strings.Repeat("a", MaxURLLength-len(prefix))
		overURL := exactURL + "b"

		metaExact := [][]string{{"title", "webhook_url"}, {"T", exactURL}}
		qExact := [][]string{
			{"question", "option_a", "option_b", "correct_option", "image_url"},
			{"Q?", "A", "B", "A", exactURL},
		}
		if _, err := ParseRows("s1", metaExact, qExact); err != nil {
			t.Fatalf("expected URL of exact length %d to pass, got %v", MaxURLLength, err)
		}

		metaOver := [][]string{{"title", "webhook_url"}, {"T", overURL}}
		if _, err := ParseRows("s1", metaOver, baseQ); err == nil || !strings.Contains(err.Error(), "webhook_url") {
			t.Fatalf("expected oversized webhook_url error, got %v", err)
		}

		qOver := [][]string{
			{"question", "option_a", "option_b", "correct_option", "image_url"},
			{"Q?", "A", "B", "A", overURL},
		}
		if _, err := ParseRows("s1", nil, qOver); err == nil || !strings.Contains(err.Error(), "image_url") {
			t.Fatalf("expected oversized image_url error, got %v", err)
		}
	})

	t.Run("OAuth batchGet enforces maxQuestionsCSVRows", func(t *testing.T) {
		sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
		var b strings.Builder
		b.WriteString(`{"valueRanges":[{"range":"Meta","values":[["title"],["T"]]},{"range":"Questions","values":[["question","option_a","option_b","correct_option"]`)
		for i := 0; i < maxQuestionsCSVRows; i++ {
			b.WriteString(`,["","A","B","A"]`)
		}
		b.WriteString(`]}]}`)
		payload := b.String()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload))
		}))
		defer srv.Close()

		_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
		if !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("expected ErrTooManyCSVRows from OAuth batchGet, got %v", err)
		}
	})
}

func TestMalformedRowAndColumnBounds(t *testing.T) {
	t.Run("ParseCSV rejects rows exceeding maxCSVColumns", func(t *testing.T) {
		wideMeta := "title" + strings.Repeat(",extra", maxCSVColumns) + "\nQuiz\n"
		validQ := "question,option_a,option_b,correct_option\nQ?,A,B,A\n"
		if _, err := ParseCSV("s1", strings.NewReader(wideMeta), strings.NewReader(validQ)); !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("expected ErrTooManyCSVColumns for wide meta CSV, got %v", err)
		}

		wideQ := "question,option_a,option_b,correct_option" + strings.Repeat(",", maxCSVColumns-3) + "\nQ?,A,B,A\n"
		if _, err := ParseCSV("s1", strings.NewReader(""), strings.NewReader(wideQ)); !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("expected ErrTooManyCSVColumns for wide questions CSV, got %v", err)
		}
	})

	t.Run("ParseCSV accepts exact maxCSVColumns boundary", func(t *testing.T) {
		exactHeader := "question,option_a,option_b,correct_option" + strings.Repeat(",", maxCSVColumns-4)
		qCSV := exactHeader + "\nQ?,A,B,A\n"
		spec, err := ParseCSV("s1", strings.NewReader(""), strings.NewReader(qCSV))
		if err != nil || len(spec.Questions) != 1 {
			t.Fatalf("expected exact maxCSVColumns (%d) to succeed, got spec=%v err=%v", maxCSVColumns, spec, err)
		}
	})

	t.Run("ParseRows rejects wide matrices and handles ragged/blank rows and duplicate headers", func(t *testing.T) {
		wideRow := make([]string, maxCSVColumns+1)
		wideRow[0] = "question"
		if _, err := ParseRows("s1", nil, [][]string{wideRow, {"Q?"}}); !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("expected ErrTooManyCSVColumns from ParseRows, got %v", err)
		}

		// First duplicate header wins; empty headers are ignored; ragged/nil/blank-prompt rows don't panic.
		qRows := [][]string{
			{"", "question", "option_a", "option_b", "correct_option", "question"},
			nil,
			{"ignored", "Real prompt?", "Yes", "No", "A", "Overwriting duplicate"},
			{"ignored", ""},
			{"ignored"},
		}
		spec, err := ParseRows("s1", nil, qRows)
		if err != nil {
			t.Fatalf("ParseRows ragged/duplicate: %v", err)
		}
		if len(spec.Questions) != 1 || spec.Questions[0].Prompt != "Real prompt?" {
			t.Fatalf("unexpected parsed questions: %+v", spec.Questions)
		}

		// Malformed short row with a prompt but missing options/answer fails cleanly.
		shortMalformed := [][]string{
			{"question", "option_a", "option_b", "correct_option"},
			{"Prompt without answer"},
		}
		if _, err := ParseRows("s1", nil, shortMalformed); err == nil || !strings.Contains(err.Error(), "missing correct_answer") {
			t.Fatalf("expected missing correct_answer error for short malformed row, got %v", err)
		}
	})

	t.Run("OAuth batchGet rejects wide column matrices before allocation", func(t *testing.T) {
		sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
		wide := make([]string, maxCSVColumns+1)
		for i := range wide {
			wide[i] = `""`
		}
		rowJSON := "[" + strings.Join(wide, ",") + "]"
		payload := `{"valueRanges":[{"range":"Meta","values":[["title"],["T"]]},{"range":"Questions","values":[` + rowJSON + `]}]}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(payload))
		}))
		defer srv.Close()

		_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
		if !errors.Is(err, ErrTooManyCSVColumns) {
			t.Fatalf("expected ErrTooManyCSVColumns from OAuth batchGet, got %v", err)
		}
	})

	t.Run("resolveOAuthTabsAndFetch enforces row and column bounds", func(t *testing.T) {
		sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
		var b strings.Builder
		b.WriteString(`{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"]`)
		for i := 0; i < maxQuestionsCSVRows; i++ {
			b.WriteString(`,["","A","B","A"]`)
		}
		b.WriteString(`]}]}`)
		rowLimitPayload := b.String()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if r.URL.Query().Get("ranges") == "Meta" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(rowLimitPayload))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Quiz"}}]}`))
		}))
		defer srv.Close()

		_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-valid", srv.URL)
		if !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("expected ErrTooManyCSVRows from resolveOAuthTabsAndFetch, got %v", err)
		}
	})
}
