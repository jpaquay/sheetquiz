package sheets

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const r3SheetID = "1CdefGhIjKlMnOpQrStUvWxYz0123456789AbCdEf"

type r3TransportFunc func(*http.Request) (*http.Response, error)

func (fn r3TransportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type r3ErrReader struct {
	prefix []byte
	pos    int
	err    error
}

func (r *r3ErrReader) Read(p []byte) (int, error) {
	if r.pos < len(r.prefix) {
		n := copy(p, r.prefix[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, r.err
}

type r3NopConn struct{ net.Conn }

func (r3NopConn) Close() error { return nil }

func r3HTTPResp(req *http.Request, status int, contentType, body string) *http.Response {
	hdr := make(http.Header)
	if contentType != "" {
		hdr.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode: status,
		Header:     hdr,
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func r3BuildDeterministicQuiz(n int) ([][]string, [][]string) {
	meta := [][]string{
		{"title", "default_time_sec", "scoring_mode", "lang"},
		{"R3 Deterministic Quiz", "20", "standard", "en"},
	}
	qRows := make([][]string, 0, n+1)
	qRows = append(qRows, []string{
		"type", "question", "option_a", "option_b", "option_c", "option_d",
		"correct_option", "correct_answer", "tolerance", "time_sec",
		"points_multiplier", "practice", "image_url", "image_alt", "explanation",
	})
	for i := 0; i < n; i++ {
		switch i % 3 {
		case 0:
			qRows = append(qRows, []string{
				"mcq",
				fmt.Sprintf("Question %03d: choose the right answer?", i+1),
				"Alpha", "Beta", "Gamma", "Delta",
				"option C)", "", "", "20", "1.5", "false",
				"https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQr/view",
				"diagram", "Short explanation",
			})
		case 1:
			qRows = append(qRows, []string{
				"text",
				fmt.Sprintf("Question %03d: name the capital?", i+1),
				"", "", "", "",
				"", "Paris|Ville Lumière|City of Light", "", "25", "1", "false",
				"gs://sheetquiz-demo-assets/pic.png",
				"city", "Accepted aliases",
			})
		default:
			qRows = append(qRows, []string{
				"number",
				fmt.Sprintf("Question %03d: approximate value?", i+1),
				"", "", "", "",
				"", "1.234,56|1234.56", "0,25", "15", "2.0", "false",
				"https://storage.googleapis.com/sheetquiz-demo/img.png?X-Goog-Signature=sig",
				"chart", "Numeric tolerance",
			})
		}
	}
	return meta, qRows
}

// -----------------------------------------------------------------------------
// Deterministic Benchmarks
// -----------------------------------------------------------------------------

func BenchmarkSheetsR3ParseRowsExactMax(b *testing.B) {
	meta, qRows := r3BuildDeterministicQuiz(MaxQuestions)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		spec, err := ParseRows(r3SheetID, meta, qRows)
		if err != nil || len(spec.Questions) != MaxQuestions {
			b.Fatalf("ParseRows err=%v len=%d", err, len(spec.Questions))
		}
	}
}

func BenchmarkSheetsR3ParseRowsMalformedReject(b *testing.B) {
	hdr := []string{"type", "question", "option_a", "option_b", "correct_option", "correct_answer", "tolerance", "time_sec", "points_multiplier", "practice"}
	cases := []struct {
		name string
		row  []string
	}{
		{"prompt_over_max", []string{"mcq", strings.Repeat("q", MaxPromptRunes+1), "A", "B", "A", "", "", "", "", ""}},
		{"bad_correct_option", []string{"mcq", "Q?", "A", "B", "D", "", "", "", "", ""}},
		{"bad_number_answer", []string{"number", "Q?", "", "", "", "42|oops", "", "", "", ""}},
		{"bad_multiplier", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "10.5", ""}},
		{"bad_practice", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", "maybe"}},
		{"unsupported_type", []string{"essay", "Q?", "A", "B", "A", "", "", "", "", ""}},
	}
	for _, tc := range cases {
		rows := [][]string{hdr, tc.row}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := ParseRows(r3SheetID, nil, rows); err == nil {
					b.Fatal("expected parse error")
				}
			}
		})
	}
}

func BenchmarkSheetsR3ParseCSVMultibyteAndRagged(b *testing.B) {
	meta, qRows := r3BuildDeterministicQuiz(60)
	var metaBuf, qBuf bytes.Buffer
	mw := csv.NewWriter(&metaBuf)
	_ = mw.WriteAll(meta)
	qw := csv.NewWriter(&qBuf)
	_ = qw.WriteAll(qRows)
	metaBytes := metaBuf.Bytes()
	qBytes := qBuf.Bytes()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		spec, err := ParseCSV(r3SheetID, bytes.NewReader(metaBytes), bytes.NewReader(qBytes))
		if err != nil || len(spec.Questions) != 60 {
			b.Fatalf("ParseCSV err=%v", err)
		}
	}
}

func BenchmarkSheetsR3SanitizeSheetText(b *testing.B) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"clean_ascii", "What is the capital of France?", "What is the capital of France?"},
		{"dirty_bidi_and_ctrl", "\ufeff\u200bHello\x00\u202eWorld\U000e0041!\tOK", "HelloWorld!\tOK"},
		{"preserve_zwj_emoji", "Family 👨‍👩‍👧‍👦 quiz", "Family 👨‍👩‍👧‍👦 quiz"},
		{"invalid_utf8", "Bad\xff\xfeBytes", "BadBytes"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if got := sanitizeSheetText(tc.in); got != tc.want {
					b.Fatalf("sanitizeSheetText=%q want %q", got, tc.want)
				}
			}
		})
	}
}

func BenchmarkSheetsR3ParseFlexibleFloat(b *testing.B) {
	cases := []struct {
		name   string
		in     string
		wantOK bool
	}{
		{"us_thousands", "1,234,567.89", true},
		{"eu_decimal", "1.234,56", true},
		{"narrow_nbsp", "1\u202f234\u00a0567,5", true},
		{"small_decimal_comma", "0,125", true},
		{"reject_hex", "0x1p4", false},
		{"reject_underscore", "1_000", false},
		{"reject_nan", "NaN", false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, err := ParseFlexibleFloat(tc.in)
				if (err == nil) != tc.wantOK {
					b.Fatalf("ParseFlexibleFloat(%q) err=%v wantOK=%v", tc.in, err, tc.wantOK)
				}
			}
		})
	}
}

func BenchmarkSheetsR3ResolveMCQCorrectIndex(b *testing.B) {
	opts := []indexedOpt{{'A', "Mercury"}, {'C', "Earth"}, {'D', "Mars"}}
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{"letter_sparse", "C", 1},
		{"prefix_fr", "choix d.", 2},
		{"numeric_pos", "2)", 1},
		{"text_match", "  mars ", 2},
		{"miss", "B", -1},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if got := resolveMCQCorrectIndex(tc.raw, opts); got != tc.want {
					b.Fatalf("resolveMCQCorrectIndex(%q)=%d want %d", tc.raw, got, tc.want)
				}
			}
		})
	}
}

func BenchmarkSheetsR3CheckMatrixBounds(b *testing.B) {
	valid := make([][]string, 200)
	for i := range valid {
		valid[i] = []string{"a", "b", "c", "d", "e"}
	}
	overflowCol := make([][]string, 10)
	overflowCol[9] = make([]string, maxCSVColumns+1)

	b.Run("valid_200x5", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := checkMatrixBounds(valid, maxQuestionsCSVRows, maxCSVColumns); err != nil {
				b.Fatalf("unexpected err=%v", err)
			}
		}
	})
	b.Run("overflow_col", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if err := checkMatrixBounds(overflowCol, maxQuestionsCSVRows, maxCSVColumns); !errors.Is(err, ErrTooManyCSVColumns) {
				b.Fatalf("err=%v want ErrTooManyCSVColumns", err)
			}
		}
	})
}

func BenchmarkSheetsR3OAuthFallbackRoundTrip(b *testing.B) {
	ctx := context.Background()
	metaJSON := `{"properties":{"title":"Bench Fallback"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`
	batchJSON := `{"valueRanges":[{"values":[["title","lang"],["Bench Fallback","fr"]]},{"values":[["question","option_a","option_b","correct_option"],["Q1","A","B","A"]]}]}`
	client := &http.Client{Transport: r3TransportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "values:batchGet") {
			if strings.Contains(r.URL.RawQuery, "%27Meta%27") {
				return r3HTTPResp(r, http.StatusOK, "application/json", batchJSON), nil
			}
			return r3HTTPResp(r, http.StatusBadRequest, "application/json", `{"error":"invalid range"}`), nil
		}
		return r3HTTPResp(r, http.StatusOK, "application/json", metaJSON), nil
	})}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		spec, err := loadFromURLWithOAuthClient(ctx, r3SheetID, "mock-token", "https://sheets.googleapis.com", client)
		if err != nil || spec.Title != "Bench Fallback" {
			b.Fatalf("spec=%+v err=%v", spec, err)
		}
	}
}

func BenchmarkSheetsR3SafeDialFallback(b *testing.B) {
	ctx := context.Background()
	ips := []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}
	lookup := func(context.Context, string) ([]net.IPAddr, error) { return ips, nil }
	errFirst := errors.New("dial timeout")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		attempt := 0
		conn, err := safeDialWithDeps(ctx, "tcp", "example.com:443", lookup, func(context.Context, string, string) (net.Conn, error) {
			attempt++
			if attempt == 1 {
				return nil, errFirst
			}
			return r3NopConn{}, nil
		})
		if err != nil || conn == nil {
			b.Fatalf("conn=%v err=%v", conn, err)
		}
		_ = conn.Close()
	}
}

func BenchmarkSheetsR3ExtractSheetID(b *testing.B) {
	cases := []struct {
		name string
		in   string
		ok   bool
	}{
		{"url_multi_account", "https://docs.google.com/spreadsheets/u/2/d/" + r3SheetID + "/edit#gid=0", true},
		{"raw_id", r3SheetID, true},
		{"reject_evil_host", "https://evil.example/spreadsheets/d/" + r3SheetID, false},
		{"reject_control", "https://docs.google.com/spreadsheets/d/" + r3SheetID + "\x07", false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, err := ExtractSheetID(tc.in)
				if (err == nil) != tc.ok {
					b.Fatalf("ExtractSheetID(%q) err=%v ok=%v", tc.in, err, tc.ok)
				}
			}
		})
	}
}

func BenchmarkSheetsR3DemoQuizAndPractice(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		base := DemoQuizForLang("fr")
		withP := WithPracticeQuestions(base, 2, "")
		if len(withP.Questions) != len(base.Questions)+2 {
			b.Fatalf("unexpected len=%d", len(withP.Questions))
		}
	}
}

// -----------------------------------------------------------------------------
// Malformed Sheet Rows & Boundary Tests
// -----------------------------------------------------------------------------

func TestSheetsR3MalformedRowsAndRuneBoundaries(t *testing.T) {
	baseQ := [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}}

	// Multibyte exact rune limits must pass; +1 rune must fail.
	runeStr := func(n int) string { return strings.Repeat("é", n) }

	if spec, err := ParseRows(r3SheetID, [][]string{{"title"}, {runeStr(MaxTitleRunes)}}, baseQ); err != nil || utf8.RuneCountInString(spec.Title) != MaxTitleRunes {
		t.Fatalf("exact MaxTitleRunes failed: err=%v", err)
	}
	if _, err := ParseRows(r3SheetID, [][]string{{"title"}, {runeStr(MaxTitleRunes + 1)}}, baseQ); err == nil {
		t.Fatal("expected error for MaxTitleRunes+1")
	}

	hdr := []string{
		"type", "question", "option_a", "option_b", "option_c", "option_d",
		"correct_option", "correct_answer", "tolerance", "time_sec",
		"points_multiplier", "practice", "dry_run", "warmup", "essai",
		"image_url", "image_alt", "explanation",
	}

	exactValid := [][]string{
		hdr,
		{
			"mcq", runeStr(MaxPromptRunes), runeStr(MaxOptionRunes), "B", "", "",
			"A", "", "", "5", "0.001", "", "oui", "non", "non",
			"https://example.com/ok.png", runeStr(MaxImageAltRunes), runeStr(MaxExplanationRunes),
		},
		{
			"text", "Max answer rune", "", "", "", "",
			"", runeStr(MaxAnswerRunes), "", "300", "10", "", "", "", "",
			"", "", "",
		},
		{
			"number", "Valid tolerance", "", "", "", "",
			"", "1.234,56|1234.56", "0,25", "20", "1.5", "false", "true", "", "",
			"", "", "",
		},
		{
			"", "Inferred MCQ", "Yes", "No", "", "",
			"", "Yes", "", "", "", "", "", "vrai", "",
			"", "", "",
		},
		{
			"", "Inferred text", "", "", "", "",
			"FallbackAns", "", "", "", "", "", "", "", "true",
			"", "", "",
		},
	}
	spec, err := ParseRows(r3SheetID, nil, exactValid)
	if err != nil {
		t.Fatalf("exactValid rows failed: %v", err)
	}
	if len(spec.Questions) != 5 {
		t.Fatalf("got %d questions, want 5", len(spec.Questions))
	}
	if !spec.Questions[0].Practice {
		t.Fatal("expected dry_run=oui to set Practice=true")
	}
	if spec.Questions[2].Practice {
		t.Fatal("expected practice=false to take precedence over dry_run=true")
	}
	if spec.Questions[3].Type != QuestionTypeMCQ || spec.Questions[3].CorrectIndex != 0 || !spec.Questions[3].Practice {
		t.Fatalf("inferred MCQ unexpected: %+v", spec.Questions[3])
	}
	if spec.Questions[4].Type != QuestionTypeText || spec.Questions[4].CorrectAnswer != "FallbackAns" || !spec.Questions[4].Practice {
		t.Fatalf("inferred text unexpected: %+v", spec.Questions[4])
	}

	// Verify answer keys are never serialized in QuestionSpec JSON.
	rawJSON, err := json.Marshal(spec.Questions[0])
	if err != nil {
		t.Fatalf("json.Marshal question err=%v", err)
	}
	for _, secret := range []string{"correct_index", "CorrectIndex", "accepted_answers", "AcceptedAnswers", "correct_answer", "CorrectAnswer", "explanation", "Explanation"} {
		if strings.Contains(string(rawJSON), secret) {
			t.Fatalf("JSON leaked hidden field %q: %s", secret, rawJSON)
		}
	}

	// Malformed rows matrix.
	malformedCases := []struct {
		name string
		row  []string
	}{
		{"prompt_multibyte_over", []string{"mcq", runeStr(MaxPromptRunes + 1), "A", "B", "", "", "A"}},
		{"option_multibyte_over", []string{"mcq", "Q", runeStr(MaxOptionRunes + 1), "B", "", "", "A"}},
		{"image_alt_multibyte_over", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "", "", "", "", "", "", runeStr(MaxImageAltRunes + 1)}},
		{"explanation_multibyte_over", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "", "", "", "", "", "", "", runeStr(MaxExplanationRunes + 1)}},
		{"answer_multibyte_over", []string{"text", "Q", "", "", "", "", "", runeStr(MaxAnswerRunes + 1)}},
		{"todo_hidden_with_zwsp", []string{"text", "Q", "", "", "", "", "", "\u200bTODO: fill later"}},
		{"second_number_alias_invalid", []string{"number", "Q", "", "", "", "", "", "10|ten"}},
		{"number_tol_negative_small", []string{"number", "Q", "", "", "", "", "", "10", "-0.0001"}},
		{"number_tol_nan", []string{"number", "Q", "", "", "", "", "", "10", "NaN"}},
		{"number_tol_inf", []string{"number", "Q", "", "", "", "", "", "10", "Inf"}},
		{"multiplier_negative", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "-1"}},
		{"multiplier_above_max", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "10.0001"}},
		{"multiplier_inf", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "Inf"}},
		{"multiplier_alpha", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "double"}},
		{"image_url_bidi_override", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "", "", "", "", "", "https://example.com/\u202eimg.png"}},
		{"image_url_bell_ctrl", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "", "", "", "", "", "https://example.com/\x07img.png"}},
		{"image_url_unicode_tag", []string{"mcq", "Q", "A", "B", "", "", "A", "", "", "", "", "", "", "", "", "https://example.com/\U000e0020img.png"}},
		{"mcq_numeric_pos_out_of_range", []string{"mcq", "Q", "A", "B", "", "", "3"}},
		{"mcq_empty_correct_both", []string{"mcq", "Q", "A", "B", "", "", "", ""}},
		{"ragged_short_row_missing_answer", []string{"mcq", "Q"}},
		{"only_separator_aliases", []string{"text", "Q", "", "", "", "", "", " | | \u200b | "}},
	}
	for _, tc := range malformedCases {
		if _, err := ParseRows(r3SheetID, nil, [][]string{hdr, tc.row}); err == nil {
			t.Errorf("malformed case %s: expected error, got nil", tc.name)
		}
	}

	// Matrix bounds checks on Meta and Questions directly.
	overMetaRows := make([][]string, maxMetaCSVRows+1)
	overMetaRows[0] = []string{"title"}
	if _, err := ParseRows(r3SheetID, overMetaRows, baseQ); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("overMetaRows err=%v want ErrTooManyCSVRows", err)
	}
	overMetaCols := [][]string{make([]string, maxCSVColumns+1)}
	if _, err := ParseRows(r3SheetID, overMetaCols, baseQ); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("overMetaCols err=%v want ErrTooManyCSVColumns", err)
	}
	overQRows := make([][]string, maxQuestionsCSVRows+1)
	overQRows[0] = []string{"question", "correct_answer"}
	if _, err := ParseRows(r3SheetID, nil, overQRows); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("overQRows err=%v want ErrTooManyCSVRows", err)
	}
	overQCols := [][]string{{"question", "correct_answer"}, make([]string, maxCSVColumns+1)}
	if _, err := ParseRows(r3SheetID, nil, overQCols); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("overQCols err=%v want ErrTooManyCSVColumns", err)
	}

	// Header-only Meta keeps defaults; ragged CSV with embedded newline parses cleanly.
	specDefaults, err := ParseCSV(
		r3SheetID,
		strings.NewReader("title,default_time_sec,scoring_mode,lang\r\n"),
		strings.NewReader("\ufeffquestion,option_a,option_b,correct_option\r\n\"Line 1\nLine 2\",One,Two,1\r\n"),
	)
	if err != nil {
		t.Fatalf("ParseCSV BOM+CRLF+multiline err=%v", err)
	}
	if specDefaults.Title != "Untitled Quiz" || specDefaults.DefaultTimeSec != 20 || specDefaults.ScoringMode != "speed" || specDefaults.Lang != "" {
		t.Fatalf("unexpected defaults: %+v", specDefaults)
	}
	if specDefaults.Questions[0].Prompt != "Line 1\nLine 2" {
		t.Fatalf("multiline prompt=%q", specDefaults.Questions[0].Prompt)
	}

	// readCSVRecords exact maxCSVRowBytes vs +1.
	exactRow := bytes.Repeat([]byte("x"), maxCSVRowBytes)
	if rows, err := readCSVRecords(exactRow, 5); err != nil || len(rows) != 1 || len(rows[0][0]) != maxCSVRowBytes {
		t.Fatalf("exact maxCSVRowBytes err=%v", err)
	}
	overRow := bytes.Repeat([]byte("x"), maxCSVRowBytes+1)
	if _, err := readCSVRecords(overRow, 5); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("maxCSVRowBytes+1 err=%v want ErrCSVRowTooLarge", err)
	}

	// Meta lang vs language precedence + valid variants.
	if s, err := ParseRows(r3SheetID, [][]string{{"lang", "language"}, {"en", "fr"}}, baseQ); err != nil || s.Lang != "en" {
		t.Fatalf("lang precedence failed: s=%+v err=%v", s, err)
	}
	for _, tc := range []struct{ raw, want string }{
		{"", ""},
		{"fr", "fr"},
		{"fr-CA", "fr"},
		{"fr_BE", "fr"},
		{"French", "fr"},
		{"français", "fr"},
		{"francais", "fr"},
		{"en", "en"},
		{"en-GB", "en"},
		{"en_US", "en"},
		{"English", "en"},
		{"anglais", "en"},
	} {
		if got, err := NormalizeQuizLang(tc.raw); err != nil || got != tc.want {
			t.Fatalf("NormalizeQuizLang(%q)=(%q,%v) want (%q,nil)", tc.raw, got, err, tc.want)
		}
	}
}

// -----------------------------------------------------------------------------
// Transport Pooling / Bounds & Immutability Tests
// -----------------------------------------------------------------------------

func TestSheetsR3TransportBoundsAndCloneIsolation(t *testing.T) {
	if safeHTTPTransport == nil || safeHTTPTransport.DialContext == nil {
		t.Fatal("safeHTTPTransport or DialContext must be configured")
	}
	if safeHTTPTransport.MaxIdleConns <= 0 || safeHTTPTransport.MaxIdleConnsPerHost <= 0 {
		t.Fatalf("expected positive idle pool bounds, got max=%d perHost=%d", safeHTTPTransport.MaxIdleConns, safeHTTPTransport.MaxIdleConnsPerHost)
	}
	if safeHTTPTransport.IdleConnTimeout <= 0 || safeHTTPTransport.TLSHandshakeTimeout <= 0 {
		t.Fatalf("expected positive timeouts, got idle=%v tls=%v", safeHTTPTransport.IdleConnTimeout, safeHTTPTransport.TLSHandshakeTimeout)
	}

	// Nil spec and clamped practice counts.
	if WithPracticeQuestions(nil, 2, "en") != nil {
		t.Fatal("WithPracticeQuestions(nil) must return nil")
	}
	if PracticeQuestionsForLang("en", 0, true) != nil || PracticeQuestionsForLang("en", -5, false) != nil {
		t.Fatal("expected nil practice slice for count <= 0")
	}
	if got := PracticeQuestionsForLang("fr", 99, true); len(got) != 2 || got[1].Type != QuestionTypeNumber {
		t.Fatalf("clamped practice unexpected: %+v", got)
	}
	base := DemoQuizForLang("en")
	origLen := len(base.Questions)
	origFirstIdx := base.Questions[0].Index
	cloned := WithPracticeQuestions(base, 5, "")
	if len(base.Questions) != origLen || base.Questions[0].Index != origFirstIdx {
		t.Fatal("WithPracticeQuestions mutated original QuizSpec")
	}
	if len(cloned.Questions) != origLen+2 {
		t.Fatalf("cloned len=%d want %d", len(cloned.Questions), origLen+2)
	}
	for i, q := range cloned.Questions {
		if q.Index != i {
			t.Fatalf("cloned question index[%d]=%d", i, q.Index)
		}
	}
	// Mutating cloned slice header / element must not alter base.
	cloned.Questions[2].Prompt = "mutated"
	if base.Questions[0].Prompt == "mutated" {
		t.Fatal("mutating cloned question affected base quiz")
	}

	// anyMatrixToStrings covers nil, string, float64, bool, and default.
	converted := anyMatrixToStrings([][]any{{nil, "hi", float64(42.5), true, struct{ X int }{7}}})
	want := []string{"", "hi", "42.5", "true", "{7}"}
	for i, w := range want {
		if converted[0][i] != w {
			t.Fatalf("converted[0][%d]=%q want %q", i, converted[0][i], w)
		}
	}
}

// -----------------------------------------------------------------------------
// Offline Mocked HTTP Retry / Fallback / Error Handling Tests
// -----------------------------------------------------------------------------

func TestSheetsR3FetchAndOAuthRetryErrorPaths(t *testing.T) {
	ctx := context.Background()
	streamErr := errors.New("connection reset mid-body")

	// fetchTabCSVBytes edge cases: HTML detection variants, prefix boundary, mid-stream read error, canceled ctx.
	fetchCases := []struct {
		name    string
		ctx     context.Context
		handler r3TransportFunc
		wantErr error
		wantSub string
	}{
		{
			name: "html_tag_without_doctype",
			ctx:  ctx,
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "text/csv", "  \xef\xbb\xbf\n<HTML><body>Login</body></HTML>"), nil
			},
			wantErr: ErrPublicSheetAuthGate,
		},
		{
			name: "html_after_512_prefix_is_not_gate",
			ctx:  ctx,
			handler: func(r *http.Request) (*http.Response, error) {
				body := "title\n" + strings.Repeat("a", 520) + "<html></html>\n"
				return r3HTTPResp(r, http.StatusOK, "text/csv", body), nil
			},
		},
		{
			name: "body_read_error",
			ctx:  ctx,
			handler: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/csv"}},
					Body:       io.NopCloser(&r3ErrReader{prefix: []byte("title\n"), err: streamErr}),
					Request:    r,
				}, nil
			},
			wantErr: streamErr,
		},
		{
			name: "context_canceled",
			ctx: func() context.Context {
				c, cancel := context.WithCancel(context.Background())
				cancel()
				return c
			}(),
			handler: func(r *http.Request) (*http.Response, error) {
				return nil, r.Context().Err()
			},
			wantErr: context.Canceled,
		},
		{
			name: "exact_max_csv_bytes_allowed",
			ctx:  ctx,
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "text/csv", strings.Repeat("a", MaxCSVBytes)), nil
			},
		},
	}
	for _, tc := range fetchCases {
		data, err := fetchTabCSVBytes(tc.ctx, &http.Client{Transport: tc.handler}, "https://docs.google.com", r3SheetID, "Meta")
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: err=%v want %v", tc.name, err, tc.wantErr)
			}
			continue
		}
		if tc.wantSub != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("%s: err=%v want sub %q", tc.name, err, tc.wantSub)
			}
			continue
		}
		if err != nil || len(data) == 0 {
			t.Errorf("%s: unexpected err=%v len=%d", tc.name, err, len(data))
		}
	}

	// OAuth primary + fallback retry error matrix (offline RoundTripper only).
	okQ := `[["question","option_a","option_b","correct_option"],["Q1","A","B","A"]]`
	overMetaJSON := fmt.Sprintf(`{"valueRanges":[{"values":%s},{"values":%s}]}`,
		mustMarshalJSON(t, make([][]string, maxMetaCSVRows+1)), okQ)
	overQColsJSON := fmt.Sprintf(`{"valueRanges":[{"values":[["title"],["T"]]},{"values":[%s]}]}`,
		mustMarshalJSON(t, make([]string, maxCSVColumns+1)))
	overQRowsJSON := fmt.Sprintf(`{"valueRanges":[{"values":[["title"],["T"]]},{"values":%s}]}`,
		mustMarshalJSON(t, make([][]string, maxQuestionsCSVRows+1)))

	oauthCases := []struct {
		name    string
		handler r3TransportFunc
		wantErr error
		wantSub string
		wantReq int
	}{
		{
			name: "200_body_read_error",
			handler: func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(&r3ErrReader{prefix: []byte(`{"valueRanges":`), err: streamErr}),
					Request:    r,
				}, nil
			},
			wantErr: streamErr,
			wantReq: 1,
		},
		{
			name: "200_body_oversize",
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "application/json", strings.Repeat("x", MaxCSVBytes+1)), nil
			},
			wantErr: ErrCSVTooLarge,
			wantReq: 1,
		},
		{
			name: "200_meta_row_bound",
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "application/json", overMetaJSON), nil
			},
			wantErr: ErrTooManyCSVRows,
			wantReq: 1,
		},
		{
			name: "200_q_col_bound",
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "application/json", overQColsJSON), nil
			},
			wantErr: ErrTooManyCSVColumns,
			wantReq: 1,
		},
		{
			name: "200_q_row_bound",
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusOK, "application/json", overQRowsJSON), nil
			},
			wantErr: ErrTooManyCSVRows,
			wantReq: 1,
		},
		{
			name: "400_non_native_doc_no_fallback",
			handler: func(r *http.Request) (*http.Response, error) {
				return r3HTTPResp(r, http.StatusBadRequest, "application/json", `{"error":"This operation is not supported for this document"}`), nil
			},
			wantSub: "not a native Google Sheet",
			wantReq: 1,
		},
		{
			name: "400_err_body_read_failure_triggers_fallback_403",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					return &http.Response{
						StatusCode: http.StatusBadRequest,
						Body:       io.NopCloser(&r3ErrReader{err: streamErr}),
						Request:    r,
					}, nil
				}
				return r3HTTPResp(r, http.StatusForbidden, "application/json", ""), nil
			},
			wantErr: ErrSheetForbidden,
			wantReq: 2,
		},
		{
			name: "400_fallback_meta_500",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusInternalServerError, "application/json", ""), nil
			},
			wantSub: "rejected request",
			wantReq: 2,
		},
		{
			name: "400_fallback_meta_bad_json",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", "{invalid"), nil
			},
			wantSub: "decode spreadsheet metadata",
			wantReq: 2,
		},
		{
			name: "400_fallback_meta_oversize",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", strings.Repeat("m", MaxCSVBytes+1)), nil
			},
			wantErr: ErrCSVTooLarge,
			wantReq: 2,
		},
		{
			name: "400_fallback_meta_whitespace_only_titles",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"   "}}]}`), nil
			},
			wantSub: "ensure a 'Questions' tab exists",
			wantReq: 2,
		},
		{
			name: "400_fallback_batch_401",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "Question") && !strings.Contains(r.URL.RawQuery, "Meta") {
						return r3HTTPResp(r, http.StatusUnauthorized, "application/json", ""), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"Question"}}]}`), nil
			},
			wantErr: ErrOAuthTokenExpired,
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_403",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "Question") && !strings.Contains(r.URL.RawQuery, "Meta") {
						return r3HTTPResp(r, http.StatusForbidden, "application/json", ""), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"Question"}}]}`), nil
			},
			wantErr: ErrSheetForbidden,
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_502",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "Question") && !strings.Contains(r.URL.RawQuery, "Meta") {
						return r3HTTPResp(r, http.StatusBadGateway, "application/json", ""), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"Question"}}]}`), nil
			},
			wantSub: "status 502",
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_bad_json",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "Question") && !strings.Contains(r.URL.RawQuery, "Meta") {
						return r3HTTPResp(r, http.StatusOK, "application/json", "{bad"), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"Question"}}]}`), nil
			},
			wantSub: "decode Google Sheets API response",
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_missing_meta_range",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "%27META%27") {
						return r3HTTPResp(r, http.StatusOK, "application/json", `{"valueRanges":[{"values":[["title"],["T"]]}]}`), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"META"}},{"properties":{"title":"Question"}}]}`), nil
			},
			wantSub: "missing Meta or Questions range",
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_missing_q_range",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "%27OnlyQ%27") {
						return r3HTTPResp(r, http.StatusOK, "application/json", `{"valueRanges":[]}`), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"OnlyQ"}}]}`), nil
			},
			wantSub: "missing Questions range",
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_meta_overflow",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "%27META%27") {
						return r3HTTPResp(r, http.StatusOK, "application/json", overMetaJSON), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"META"}},{"properties":{"title":"Question"}}]}`), nil
			},
			wantErr: ErrTooManyCSVRows,
			wantReq: 3,
		},
		{
			name: "400_fallback_batch_q_only_overflow",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "%27OnlyQ%27") {
						body := fmt.Sprintf(`{"valueRanges":[{"values":%s}]}`, mustMarshalJSON(t, make([][]string, maxQuestionsCSVRows+1)))
						return r3HTTPResp(r, http.StatusOK, "application/json", body), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"OnlyQ"}}]}`), nil
			},
			wantErr: ErrTooManyCSVRows,
			wantReq: 3,
		},
		{
			name: "400_fallback_success_singular_question_and_meta",
			handler: func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.Path, "values:batchGet") {
					if strings.Contains(r.URL.RawQuery, "%27META%27") {
						body := fmt.Sprintf(`{"valueRanges":[{"values":[["title","lang"],["Fallback OK","fr"]]},{"values":%s}]}`, okQ)
						return r3HTTPResp(r, http.StatusOK, "application/json", body), nil
					}
					return r3HTTPResp(r, http.StatusBadRequest, "application/json", "bad range"), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"META"}},{"properties":{"title":"Question"}}]}`), nil
			},
			wantReq: 3,
		},
	}

	for _, tc := range oauthCases {
		var calls atomic.Int32
		client := &http.Client{Transport: r3TransportFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return tc.handler(r)
		})}
		spec, err := loadFromURLWithOAuthClient(ctx, r3SheetID, "mock-token", "https://sheets.googleapis.com", client)
		if int(calls.Load()) != tc.wantReq {
			t.Errorf("%s: calls=%d want %d", tc.name, calls.Load(), tc.wantReq)
		}
		if tc.wantErr != nil {
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: err=%v want %v", tc.name, err, tc.wantErr)
			}
			continue
		}
		if tc.wantSub != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Errorf("%s: err=%v want substring %q", tc.name, err, tc.wantSub)
			}
			continue
		}
		if err != nil || spec.Title != "Fallback OK" || spec.Lang != "fr" {
			t.Errorf("%s: spec=%+v err=%v", tc.name, spec, err)
		}
	}

	// safeDialWithDeps retry exhausts all IPs and returns last error, and stops on mid-loop cancel.
	err1 := errors.New("dial err 1")
	err2 := errors.New("dial err 2")
	var dialIdx int
	_, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		dialIdx++
		if dialIdx == 1 {
			return nil, err1
		}
		return nil, err2
	})
	if !errors.Is(err, err2) || dialIdx != 2 {
		t.Fatalf("exhausted retry err=%v dialIdx=%d", err, dialIdx)
	}

	midCtx, midCancel := context.WithCancel(context.Background())
	dialIdx = 0
	_, err = safeDialWithDeps(midCtx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		dialIdx++
		midCancel()
		return nil, err1
	})
	if !errors.Is(err, context.Canceled) || dialIdx != 1 {
		t.Fatalf("mid-loop cancel err=%v dialIdx=%d", err, dialIdx)
	}
}

func mustMarshalJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return string(b)
}

// -----------------------------------------------------------------------------
// Concurrent -race Error-Path & Bounds Tests
// -----------------------------------------------------------------------------

func TestSheetsR3ConcurrentErrorPathsAndFallbackRace(t *testing.T) {
	ctx := context.Background()
	base := DemoQuizForLang("en")
	meta, qRows := r3BuildDeterministicQuiz(30)
	badQRows := [][]string{
		{"type", "question", "option_a", "option_b", "correct_option", "correct_answer"},
		{"mcq", "Bad?", "OnlyOne", "", "A", ""},
	}
	metaOK := "title,lang\nRace R3,en\n"
	qOK := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"
	metaFallback := `{"properties":{"title":"Race Fallback"},"sheets":[{"properties":{"title":"Question"}}]}`
	batchFallback := `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q1","A","B","A"]]}]}`

	var totalReqs atomic.Int64
	client := &http.Client{Transport: r3TransportFunc(func(r *http.Request) (*http.Response, error) {
		n := totalReqs.Add(1)
		switch {
		case strings.Contains(r.URL.Path, "values:batchGet"):
			if strings.Contains(r.URL.RawQuery, "%27Question%27") {
				if n%5 == 0 {
					return r3HTTPResp(r, http.StatusUnauthorized, "application/json", ""), nil
				}
				return r3HTTPResp(r, http.StatusOK, "application/json", batchFallback), nil
			}
			// Force fallback path every time.
			return r3HTTPResp(r, http.StatusBadRequest, "application/json", "range mismatch"), nil
		case strings.Contains(r.URL.Path, "/v4/spreadsheets/"):
			return r3HTTPResp(r, http.StatusOK, "application/json", metaFallback), nil
		case r.URL.Query().Get("sheet") == "Meta":
			if n%7 == 0 {
				return r3HTTPResp(r, http.StatusOK, "text/html", "<html>Sign in</html>"), nil
			}
			return r3HTTPResp(r, http.StatusOK, "text/csv", metaOK), nil
		default:
			if n%11 == 0 {
				return r3HTTPResp(r, http.StatusInternalServerError, "text/csv", ""), nil
			}
			return r3HTTPResp(r, http.StatusOK, "text/csv", qOK), nil
		}
	})}

	pubClient := NewSafeHTTPClient(time.Second)
	oauthClient := newSafeOAuthHTTPClient(time.Second)
	ips := []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}
	lookup := func(context.Context, string) ([]net.IPAddr, error) { return ips, nil }

	var wg sync.WaitGroup
	const workers = 10
	const iters = 25
	for g := 0; g < workers; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				if _, err := ParseRows(r3SheetID, meta, qRows); err != nil {
					t.Errorf("worker %d: valid ParseRows err=%v", id, err)
				}
				if _, err := ParseRows(r3SheetID, meta, badQRows); err == nil {
					t.Errorf("worker %d: expected error for malformed row", id)
				}
				if _, err := ParseCSV(r3SheetID, strings.NewReader(metaOK), strings.NewReader("question,correct_answer\n\"unclosed,A")); err == nil {
					t.Errorf("worker %d: expected malformed CSV error", id)
				}

				if _, err := loadFromURLWithOAuthClient(ctx, r3SheetID, "tok", "https://sheets.googleapis.com", client); err != nil && !errors.Is(err, ErrOAuthTokenExpired) {
					t.Errorf("worker %d: unexpected oauth err=%v", id, err)
				}
				if _, err := loadFromURLWithClient(ctx, r3SheetID, "https://docs.google.com", client); err != nil && !errors.Is(err, ErrPublicSheetAuthGate) && !strings.Contains(err.Error(), "status 500") {
					t.Errorf("worker %d: unexpected public err=%v", id, err)
				}

				// Concurrent redirect checks.
				reqOrig, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/a", nil)
				reqOrig.Header.Set("Authorization", "Bearer mock")
				reqCross, _ := http.NewRequest(http.MethodGet, "https://example.com/b", nil)
				reqCross.Header = reqOrig.Header.Clone()
				if err := pubClient.CheckRedirect(reqCross, []*http.Request{reqOrig}); err != nil || reqCross.Header.Get("Authorization") != "" {
					t.Errorf("worker %d: public redirect check failed err=%v", id, err)
				}
				if err := oauthClient.CheckRedirect(reqCross, []*http.Request{reqOrig}); err == nil {
					t.Errorf("worker %d: oauth redirect must reject off-host", id)
				}

				// Concurrent safeDialWithDeps retry fallback.
				var try atomic.Int32
				conn, err := safeDialWithDeps(ctx, "tcp", "example.com:443", lookup, func(context.Context, string, string) (net.Conn, error) {
					if try.Add(1) == 1 {
						return nil, errors.New("first fail")
					}
					return r3NopConn{}, nil
				})
				if err != nil || conn == nil {
					t.Errorf("worker %d: safeDial fallback err=%v", id, err)
				} else {
					_ = conn.Close()
				}

				// Concurrent clone isolation & helpers.
				cl := WithPracticeQuestions(base, i%3, "fr")
				if len(base.Questions) != 5 || len(cl.Questions) != 5+(i%3) {
					t.Errorf("worker %d: clone invariant broken", id)
				}
				_ = IsBlockedIP(net.ParseIP("198.18.0.1"))
				_ = NormalizeImageURL("https://storage.cloud.google.com/b/o.png?authuser=0")
				_, _ = ParseFlexibleFloat("1.234,56")
				_, _ = ExtractSheetID(r3SheetID)
				_ = sanitizeSheetText("\u202eHello\x00World")
			}
		}(g)
	}
	wg.Wait()
	if totalReqs.Load() == 0 {
		t.Fatal("expected mocked HTTP requests")
	}
}
