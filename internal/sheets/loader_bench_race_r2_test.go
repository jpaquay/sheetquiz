package sheets

import (
	"bytes"
	"context"
	"encoding/csv"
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
)

const r2SheetID = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

type r2TransportFunc func(*http.Request) (*http.Response, error)

func (fn r2TransportFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type r2FailReader struct{ err error }

func (r r2FailReader) Read([]byte) (int, error) { return 0, r.err }

func r2HTTPResp(req *http.Request, status int, contentType, body string) *http.Response {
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

func r2BuildSampleMatrices(n int) ([][]string, [][]string) {
	meta := [][]string{
		{"title", "default_time_sec", "scoring_mode", "lang"},
		{"R2 Bench Quiz", "20", "speed", "fr"},
	}
	qRows := make([][]string, 0, n+1)
	qRows = append(qRows, []string{"type", "question", "option_a", "option_b", "option_c", "option_d", "correct_option", "correct_answer", "tolerance", "time_sec", "points_multiplier", "practice", "image_url", "explanation"})
	for i := 0; i < n; i++ {
		switch i % 3 {
		case 0:
			qRows = append(qRows, []string{"mcq", fmt.Sprintf("MCQ %d?", i+1), "Alpha", "Beta", "Gamma", "Delta", "B", "", "", "20", "1.5", "false", "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQr/view", "Expl"})
		case 1:
			qRows = append(qRows, []string{"text", fmt.Sprintf("Text %d?", i+1), "", "", "", "", "", "Paris|Ville Lumière", "", "25", "1", "false", "https://storage.googleapis.com/bucket/img.png", "Expl"})
		default:
			qRows = append(qRows, []string{"number", fmt.Sprintf("Num %d?", i+1), "", "", "", "", "", "1.234,56|1234.56", "0,5", "15", "2", "false", "", "Expl"})
		}
	}
	return meta, qRows
}

func BenchmarkLoaderR2ParseRows(b *testing.B) {
	meta, qRows := r2BuildSampleMatrices(100)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		spec, err := ParseRows(r2SheetID, meta, qRows)
		if err != nil || len(spec.Questions) != 100 {
			b.Fatalf("err=%v spec=%v", err, spec)
		}
	}
}

func BenchmarkLoaderR2ParseCSVLargeValid(b *testing.B) {
	meta, qRows := r2BuildSampleMatrices(150)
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
		spec, err := ParseCSV(r2SheetID, bytes.NewReader(metaBytes), bytes.NewReader(qBytes))
		if err != nil || len(spec.Questions) != 150 {
			b.Fatalf("err=%v spec=%v", err, spec)
		}
	}
}

func BenchmarkLoaderR2NormalizeImageURL(b *testing.B) {
	cases := []struct{ name, url string }{
		{"gcs_signed_passthrough", "https://storage.googleapis.com/bucket/obj.png?X-Goog-Signature=abc123&X-Goog-Algorithm=GOOG4-RSA-SHA256"},
		{"storage_cloud_console", "https://storage.cloud.google.com/bucket/obj.png?authuser=1&generation=9"},
		{"gs_uri", "gs://my-bucket/path/to/image.png"},
		{"drive_file_path", "https://drive.google.com/file/u/1/d/1AbCdEfGhIjKlMnOpQr/view?usp=sharing"},
		{"drive_thumbnail_resourcekey", "https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQr&sz=w800&resourcekey=rk-1"},
		{"dropbox_scl", "https://www.dropbox.com/scl/fi/abcdef12345/pic.png?rlkey=xyz&dl=0"},
		{"image_formula", `=IMAGE("https://example.com/pic.png", 1)`},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if NormalizeImageURL(tc.url) == "" {
					b.Fatal("empty")
				}
			}
		})
	}
}

func BenchmarkLoaderR2IsBlockedIP(b *testing.B) {
	cases := []struct {
		name string
		ip   net.IP
		want bool
	}{
		{"ipv4_public", net.ParseIP("8.8.8.8"), false},
		{"ipv4_cgnat", net.ParseIP("100.64.0.1"), true},
		{"ipv4_link_local", net.ParseIP("169.254.169.254"), true},
		{"ipv6_public", net.ParseIP("2606:2800:220:1:248:1893:25c8:1946"), false},
		{"ipv6_ula", net.ParseIP("fd12:3456:789a::1"), true},
		{"ipv6_nat64", net.ParseIP("64:ff9b::10.0.0.1"), true},
		{"ipv6_siit_private", net.ParseIP("::ffff:0:10.0.0.1"), true},
		{"ipv6_6to4", net.ParseIP("2002:0808:0808::1"), true},
		{"ipv6_teredo", net.ParseIP("2001:0000:4136:e378::1"), true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if got := IsBlockedIP(tc.ip); got != tc.want {
					b.Fatalf("IsBlockedIP(%s)=%v want %v", tc.ip, got, tc.want)
				}
			}
		})
	}
}

func BenchmarkLoaderR2WithPracticeQuestions(b *testing.B) {
	base := DemoQuizForLang("en")
	mcqOnly := &QuizSpec{Title: "MCQ", Lang: "fr", Questions: []QuestionSpec{{Index: 0, Type: QuestionTypeMCQ, Prompt: "Q", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15}}}
	b.Run("en_0", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if len(WithPracticeQuestions(base, 0, "en").Questions) != 5 {
				b.Fatal("bad len")
			}
		}
	})
	b.Run("en_2_open", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if len(WithPracticeQuestions(base, 2, "en").Questions) != 7 {
				b.Fatal("bad len")
			}
		}
	})
	b.Run("fr_2_mcq_only", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if len(WithPracticeQuestions(mcqOnly, 2, "fr").Questions) != 3 {
				b.Fatal("bad len")
			}
		}
	})
}

func BenchmarkLoaderR2ValidateHTTPSURL(b *testing.B) {
	cases := []struct {
		name string
		url  string
		ok   bool
	}{
		{"valid_public", "https://example.com/images/q1.png", true},
		{"blocked_localhost", "https://localhost/hook", false},
		{"obfuscated_hex", "https://0x7f000001/hook", false},
		{"control_rune", "https://example.com/\x00img.png", false},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if got := validateHTTPSURL(tc.url, true) == nil; got != tc.ok {
					b.Fatalf("url=%q ok=%v want %v", tc.url, got, tc.ok)
				}
			}
		})
	}
}

func TestLoaderR2ReadBoundedAndCSVErrorPaths(t *testing.T) {
	if _, err := readBounded(nil, 10); err == nil {
		t.Fatal("expected error for nil reader")
	}
	if _, err := readBounded(strings.NewReader("a"), -1); err == nil {
		t.Fatal("expected error for negative limit")
	}
	if got, err := readBounded(strings.NewReader("12345"), 5); err != nil || string(got) != "12345" {
		t.Fatalf("exact boundary got=(%q,%v)", got, err)
	}
	if _, err := readBounded(strings.NewReader("123456"), 5); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("err=%v, want ErrCSVTooLarge", err)
	}
	sentinel := errors.New("disk read boom")
	if _, err := readBounded(r2FailReader{err: sentinel}, 10); !errors.Is(err, sentinel) {
		t.Fatalf("err=%v, want %v", err, sentinel)
	}
	if _, err := ParseCSV("s1", r2FailReader{err: sentinel}, strings.NewReader("")); !errors.Is(err, sentinel) {
		t.Fatalf("meta reader err=%v", err)
	}
	if _, err := ParseCSV("s1", strings.NewReader("title\nOk"), r2FailReader{err: sentinel}); !errors.Is(err, sentinel) {
		t.Fatalf("questions reader err=%v", err)
	}
	oversized := bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
	if _, err := ParseCSV("s1", oversized, strings.NewReader("")); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("oversized meta err=%v", err)
	}
	oversizedQ := bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
	if _, err := ParseCSV("s1", strings.NewReader("title\nOk"), oversizedQ); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("oversized q err=%v", err)
	}
	if _, err := ParseCSV("s1", strings.NewReader("title\nOk"), strings.NewReader("question,option_a,option_b,correct_option\n\"unclosed,A,B,A")); err == nil {
		t.Fatal("expected CSV parse error for unclosed quote")
	}
	hugeMeta := "title\n" + strings.Repeat("m", maxCSVRowBytes+1)
	if _, err := ParseCSV("s1", strings.NewReader(hugeMeta), strings.NewReader("question,correct_answer\nQ,A")); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("huge meta row err=%v", err)
	}
	// readCSVRecords exact boundary checks.
	if rows, err := readCSVRecords([]byte("a,b\nc,d\n"), 2); err != nil || len(rows) != 2 {
		t.Fatalf("exact maxRows=(%d,%v)", len(rows), err)
	}
	if _, err := readCSVRecords([]byte("a\nb\nc\n"), 2); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("maxRows+1 err=%v", err)
	}
	if rows, err := readCSVRecords([]byte("a\nb\nc\nd\n"), 0); err != nil || len(rows) != 4 {
		t.Fatalf("maxRows=0 got=(%d,%v)", len(rows), err)
	}
	exactCols := strings.Repeat("c,", maxCSVColumns-1) + "c\n"
	if rows, err := readCSVRecords([]byte(exactCols), 0); err != nil || len(rows[0]) != maxCSVColumns {
		t.Fatalf("exactCols err=%v", err)
	}
	overCols := strings.Repeat("c,", maxCSVColumns) + "c\n"
	if _, err := readCSVRecords([]byte(overCols), 0); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("overCols err=%v", err)
	}
}

func TestLoaderR2ParseRowsDeeperErrorPaths(t *testing.T) {
	baseQ := [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}}
	metaCases := []struct {
		name string
		meta [][]string
	}{
		{"title_too_long", [][]string{{"title"}, {strings.Repeat("T", MaxTitleRunes+1)}}},
		{"time_non_int", [][]string{{"default_time_sec"}, {"abc"}}},
		{"time_low", [][]string{{"default_time_sec"}, {"4"}}},
		{"time_high", [][]string{{"default_time_sec"}, {"301"}}},
		{"scoring_invalid", [][]string{{"scoring_mode"}, {"turbo"}}},
		{"webhook_http", [][]string{{"webhook_url"}, {"http://example.com/hook"}}},
		{"webhook_userinfo", [][]string{{"webhook_url"}, {"https://user:pass@example.com/hook"}}},
		{"webhook_private_ip", [][]string{{"webhook_url"}, {"https://10.0.0.1/hook"}}},
		{"webhook_control", [][]string{{"webhook_url"}, {"https://example.com/\x00hook"}}},
		{"webhook_too_long", [][]string{{"webhook_url"}, {"https://example.com/" + strings.Repeat("a", MaxURLLength)}}},
		{"lang_invalid_long", [][]string{{"language"}, {strings.Repeat("z", maxErrValueRunes+20)}}},
	}
	for _, tc := range metaCases {
		if _, err := ParseRows(r2SheetID, tc.meta, baseQ); err == nil {
			t.Fatalf("meta case %s: expected error", tc.name)
		}
	}
	if spec, err := ParseRows(r2SheetID, [][]string{{"default_time_sec", "scoring_mode", "language"}, {"5", "vitesse", "fr_FR"}}, baseQ); err != nil || spec.DefaultTimeSec != 5 || spec.ScoringMode != "speed" || spec.Lang != "fr" {
		t.Fatalf("valid meta edge=%+v err=%v", spec, err)
	}
	if spec, err := ParseRows(r2SheetID, [][]string{{"default_time_sec", "lang"}, {"300", "en-US"}}, baseQ); err != nil || spec.DefaultTimeSec != 300 || spec.Lang != "en" {
		t.Fatalf("valid meta max=%+v err=%v", spec, err)
	}

	// Header errors & duplicate header with BOM/invisible runes.
	if _, err := ParseRows(r2SheetID, nil, [][]string{{"question"}}); err == nil {
		t.Fatal("expected error for <2 qRows")
	}
	if _, err := ParseRows(r2SheetID, nil, [][]string{{"option_a", "correct_option"}, {"A", "A"}}); err == nil {
		t.Fatal("expected error for missing question column")
	}
	if _, err := ParseRows(r2SheetID, nil, [][]string{{"question", "option_a"}, {"Q", "A"}}); err == nil {
		t.Fatal("expected error for missing correct column")
	}
	dupQ := [][]string{{"\ufeff\u200bquestion", "question", "option_a", "option_b", "correct_option"}, {"Real", "Ignored", "A", "B", "choix a."}}
	if spec, err := ParseRows(r2SheetID, nil, dupQ); err != nil || spec.Questions[0].Prompt != "Real" || spec.Questions[0].CorrectIndex != 0 {
		t.Fatalf("dup header spec=%+v err=%v", spec, err)
	}

	// Question bounds & type error cases.
	hdr := []string{"type", "question", "option_a", "option_b", "option_c", "correct_option", "correct_answer", "tolerance", "time_sec", "points_multiplier", "practice", "image_url", "image_alt", "explanation"}
	qCases := []struct {
		name string
		row  []string
	}{
		{"prompt_too_long", []string{"mcq", strings.Repeat("p", MaxPromptRunes+1), "A", "B", "", "A", "", "", "", "", "", "", "", ""}},
		{"option_too_long", []string{"mcq", "Q", strings.Repeat("o", MaxOptionRunes+1), "B", "", "A", "", "", "", "", "", "", "", ""}},
		{"image_alt_too_long", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "", "", strings.Repeat("a", MaxImageAltRunes+1), ""}},
		{"explanation_too_long", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "", "", "", strings.Repeat("e", MaxExplanationRunes+1)}},
		{"time_sec_low", []string{"mcq", "Q", "A", "B", "", "A", "", "", "4", "", "", "", "", ""}},
		{"time_sec_high", []string{"mcq", "Q", "A", "B", "", "A", "", "", "301", "", "", "", "", ""}},
		{"image_url_tag_rune", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "", "https://example.com/\U000e0001x.png", "", ""}},
		{"image_url_http", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "", "http://example.com/x.png", "", ""}},
		{"image_url_obfuscated_ip", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "", "https://2130706433/x.png", "", ""}},
		{"mult_zero", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "0", "", "", "", ""}},
		{"mult_high", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "10.01", "", "", "", ""}},
		{"mult_nan", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "NaN", "", "", "", ""}},
		{"practice_invalid", []string{"mcq", "Q", "A", "B", "", "A", "", "", "", "", "maybe", "", "", ""}},
		{"mcq_one_option", []string{"mcq", "Q", "A", "", "", "A", "", "", "", "", "", "", "", ""}},
		{"mcq_sparse_missing_B", []string{"mcq", "Q", "A", "", "C", "B", "", "", "", "", "", "", "", ""}},
		{"text_empty", []string{"text", "Q", "", "", "", "", "|||", "", "", "", "", "", "", ""}},
		{"text_todo", []string{"text", "Q", "", "", "", "", "TODO: answer", "", "", "", "", "", "", ""}},
		{"text_alias_too_long", []string{"text", "Q", "", "", "", "", strings.Repeat("a", MaxAnswerRunes+1), "", "", "", "", "", "", ""}},
		{"text_too_many_aliases", []string{"text", "Q", "", "", "", "", strings.Repeat("a|", MaxAnswerAliases) + "extra", "", "", "", "", "", "", ""}},
		{"number_non_numeric", []string{"number", "Q", "", "", "", "", "not-a-number", "", "", "", "", "", "", ""}},
		{"number_neg_tol", []string{"number", "Q", "", "", "", "", "42", "-0.1", "", "", "", "", "", ""}},
		{"number_bad_tol", []string{"number", "Q", "", "", "", "", "42", "abc", "", "", "", "", "", ""}},
		{"unsupported_type", []string{"matching", "Q", "A", "B", "", "A", "", "", "", "", "", "", "", ""}},
		{"all_blank_prompts", []string{"mcq", "   ", "A", "B", "", "A", "", "", "", "", "", "", "", ""}},
	}
	for _, tc := range qCases {
		if _, err := ParseRows(r2SheetID, nil, [][]string{hdr, tc.row}); err == nil {
			t.Fatalf("question case %s: expected error", tc.name)
		}
	}

	// Valid sparse MCQ with C, exact MaxQuestions allowed, MaxQuestions+1 rejected, -0.0 tol normalized.
	sparseRows := [][]string{
		hdr,
		{"qcm", "Sparse?", "First", "", "Third", "C", "", "", "", "10", "oui", "", "", ""},
		{"nombre", "NegZero?", "", "", "", "", "42", "-0.0", "", "1", "non", "", "", ""},
		{"texte", "MaxAlias?", "", "", "", "", strings.TrimSuffix(strings.Repeat("ok|", MaxAnswerAliases), "|"), "", "", "1", "faux", "", "", ""},
	}
	spec, err := ParseRows(r2SheetID, nil, sparseRows)
	if err != nil {
		t.Fatalf("valid sparse rows err=%v", err)
	}
	if spec.Questions[0].CorrectIndex != 1 || !spec.Questions[0].Practice || spec.Questions[1].Tolerance != 0 || len(spec.Questions[2].AcceptedAnswers) != MaxAnswerAliases {
		t.Fatalf("unexpected sparse spec: %+v", spec.Questions)
	}
	if got := resolveMCQCorrectIndex("choice 2)", []indexedOpt{{'A', "x"}, {'C', "y"}}); got != 1 {
		t.Fatalf("resolveMCQCorrectIndex=%d", got)
	}
	if got := resolveMCQCorrectIndex("  y ", []indexedOpt{{'A', "x"}, {'C', "y"}}); got != 1 {
		t.Fatalf("resolveMCQCorrectIndex text=%d", got)
	}

	// Exact MaxQuestions succeeds; MaxQuestions+1 fails.
	many := make([][]string, 0, MaxQuestions+2)
	many = append(many, []string{"question", "option_a", "option_b", "correct_option"})
	for i := 0; i < MaxQuestions; i++ {
		many = append(many, []string{"Q", "A", "B", "A"})
	}
	if s, err := ParseRows(r2SheetID, nil, many); err != nil || len(s.Questions) != MaxQuestions {
		t.Fatalf("exact MaxQuestions err=%v", err)
	}
	many = append(many, []string{"Q", "A", "B", "A"})
	if _, err := ParseRows(r2SheetID, nil, many); err == nil {
		t.Fatal("expected error for MaxQuestions+1")
	}
}

func TestLoaderR2PublicFetchAndOAuthErrorPathsInMemory(t *testing.T) {
	ctx := context.Background()
	neverClient := &http.Client{Transport: r2TransportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("transport must not be called")
		return nil, nil
	})}
	if _, err := loadFromURLWithClient(ctx, "http://evil.com/x", "https://docs.google.com", neverClient); err == nil {
		t.Fatal("expected ExtractSheetID error")
	}
	if _, err := loadFromURLWithOAuthClient(ctx, r2SheetID, "bad token\n", "https://sheets.googleapis.com", neverClient); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("bad token err=%v", err)
	}
	for _, tok := range []string{"", " ", "a b", "a\x7fb", "a\rb"} {
		if isValidBearerToken(tok) {
			t.Fatalf("expected invalid token %q", tok)
		}
	}
	if got := quoteSheetRange("Bob's Quiz"); got != "'Bob''s Quiz'" {
		t.Fatalf("quoteSheetRange=%q", got)
	}

	// Public fetch error matrix: Meta 403, BOM HTML gate, oversized, transport error; Questions 500 & HTML gate.
	metaOK := "title\nMy Quiz\n"
	qOK := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"
	pubCases := []struct {
		name    string
		handler r2TransportFunc
		wantSub string
	}{
		{"meta_403", func(r *http.Request) (*http.Response, error) { return r2HTTPResp(r, 403, "text/csv", ""), nil }, "fetch Meta tab"},
		{"meta_bom_html", func(r *http.Request) (*http.Response, error) {
			return r2HTTPResp(r, 200, "text/csv", "\xef\xbb\xbf  <!DOCTYPE html><html>sign in</html>"), nil
		}, ErrPublicSheetAuthGate.Error()},
		{"meta_oversized", func(r *http.Request) (*http.Response, error) {
			return r2HTTPResp(r, 200, "text/csv", strings.Repeat("x", MaxCSVBytes+1)), nil
		}, ErrCSVTooLarge.Error()},
		{"meta_transport_err", func(r *http.Request) (*http.Response, error) { return nil, errors.New("boom") }, "boom"},
		{"q_500", func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("sheet") == "Meta" {
				return r2HTTPResp(r, 200, "text/csv", metaOK), nil
			}
			return r2HTTPResp(r, 500, "text/csv", ""), nil
		}, "fetch Questions tab"},
		{"q_html", func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("sheet") == "Meta" {
				return r2HTTPResp(r, 200, "text/csv", metaOK), nil
			}
			return r2HTTPResp(r, 200, "text/html; charset=utf-8", "nope"), nil
		}, ErrPublicSheetAuthGate.Error()},
		{"happy_path", func(r *http.Request) (*http.Response, error) {
			if r.URL.Query().Get("sheet") == "Meta" {
				return r2HTTPResp(r, 200, "text/csv", metaOK), nil
			}
			return r2HTTPResp(r, 200, "text/csv", qOK), nil
		}, ""},
	}
	for _, tc := range pubCases {
		spec, err := loadFromURLWithClient(ctx, r2SheetID, "https://docs.google.com", &http.Client{Transport: tc.handler})
		if tc.wantSub == "" {
			if err != nil || spec.Title != "My Quiz" {
				t.Fatalf("%s: spec=%+v err=%v", tc.name, spec, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: err=%v want substring %q", tc.name, err, tc.wantSub)
		}
	}

	// OAuth error matrix & fallback tab resolution.
	oauthCases := []struct {
		name    string
		handler r2TransportFunc
		wantSub string
	}{
		{"401", func(r *http.Request) (*http.Response, error) { return r2HTTPResp(r, 401, "application/json", ""), nil }, ErrOAuthTokenExpired.Error()},
		{"403", func(r *http.Request) (*http.Response, error) { return r2HTTPResp(r, 403, "application/json", ""), nil }, ErrSheetForbidden.Error()},
		{"404", func(r *http.Request) (*http.Response, error) { return r2HTTPResp(r, 404, "application/json", ""), nil }, "not found"},
		{"503", func(r *http.Request) (*http.Response, error) { return r2HTTPResp(r, 503, "application/json", ""), nil }, "status 503"},
		{"400_non_native", func(r *http.Request) (*http.Response, error) {
			return r2HTTPResp(r, 400, "application/json", `{"error":"FAILED_PRECONDITION"}`), nil
		}, "not a native Google Sheet"},
		{"200_missing_ranges", func(r *http.Request) (*http.Response, error) {
			return r2HTTPResp(r, 200, "application/json", `{"valueRanges":[{"values":[["title"]]}]}`), nil
		}, "missing Meta or Questions range"},
		{"200_bad_json", func(r *http.Request) (*http.Response, error) {
			return r2HTTPResp(r, 200, "application/json", `{bad`), nil
		}, "decode Google Sheets API response"},
		{"400_fallback_meta_401", func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				return r2HTTPResp(r, 400, "application/json", `bad range`), nil
			}
			return r2HTTPResp(r, 401, "application/json", ""), nil
		}, ErrOAuthTokenExpired.Error()},
		{"400_fallback_meta_no_qtab", func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				return r2HTTPResp(r, 400, "application/json", `bad range`), nil
			}
			return r2HTTPResp(r, 200, "application/json", `{"sheets":[{"properties":{"title":"Meta"}}]}`), nil
		}, "ensure a 'Questions' tab exists"},
		{"400_fallback_quoted_tab_title", func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if r.URL.Query().Get("ranges") == "'Bob''s Q'" {
					return r2HTTPResp(r, 200, "application/json", `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q",true,12.5,"A"]]}]}`), nil
				}
				return r2HTTPResp(r, 400, "application/json", `bad range`), nil
			}
			return r2HTTPResp(r, 200, "application/json", `{"properties":{"title":"Fallback Title"},"sheets":[{"properties":{"title":"Bob's Q"}}]}`), nil
		}, ""},
	}
	for _, tc := range oauthCases {
		spec, err := loadFromURLWithOAuthClient(ctx, r2SheetID, "valid-token", "https://sheets.googleapis.com", &http.Client{Transport: tc.handler})
		if tc.wantSub == "" {
			if err != nil || spec.Title != "Fallback Title" || spec.Questions[0].Options[0] != "true" || spec.Questions[0].Options[1] != "12.5" {
				t.Fatalf("%s: spec=%+v err=%v", tc.name, spec, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: err=%v want substring %q", tc.name, err, tc.wantSub)
		}
	}
}

func TestLoaderR2SafeDialRedirectAndHelpersErrors(t *testing.T) {
	ctx := context.Background()
	dialCalls := 0
	noDial := func(context.Context, string, string) (net.Conn, error) {
		dialCalls++
		return nil, errors.New("must not dial")
	}
	// Missing port.
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com", nil, noDial); err == nil {
		t.Fatal("expected split host port error")
	}
	// Blocked hostnames.
	for _, host := range []string{"localhost", "LOCALHOST.", "sub.localhost", "foo.local", "svc.internal", "app.svc", "metadata", "metadata.goog", "instance-data"} {
		if !isBlockedHostname(host) {
			t.Fatalf("expected blocked host %q", host)
		}
		if _, err := safeDialWithDeps(ctx, "tcp", host+":443", nil, noDial); err == nil {
			t.Fatalf("expected dial rejection for %q", host)
		}
	}
	// Lookup error & empty lookup.
	lookupErr := errors.New("dns failure")
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) { return nil, lookupErr }, noDial); !errors.Is(err, lookupErr) {
		t.Fatalf("err=%v", err)
	}
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }, noDial); err == nil {
		t.Fatal("expected empty resolution error")
	}
	// Mixed [public, blocked] must reject before dialing anything.
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("169.254.169.254")}}, nil
	}, noDial); err == nil || dialCalls != 0 {
		t.Fatalf("expected reject with 0 dials, err=%v dials=%d", err, dialCalls)
	}
	// Fallback succeeds on second IP; cancelled ctx stops before dialing.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	attempts := 0
	conn, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("first failed")
		}
		return c1, nil
	})
	if err != nil || conn != c1 || attempts != 2 {
		t.Fatalf("fallback conn=%v err=%v attempts=%d", conn, err, attempts)
	}
	cCtx, cCancel := context.WithCancel(context.Background())
	cCancel()
	if _, err := safeDialWithDeps(cCtx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}, noDial); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Redirect policies.
	pubClient := NewSafeHTTPClient(time.Second)
	origin, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/a", nil)
	origin.Header.Set("Authorization", "Bearer tok")
	origin.Header.Set("Cookie", "sid=1")
	cross, _ := http.NewRequest(http.MethodGet, "https://example.com/b", nil)
	cross.Header = origin.Header.Clone()
	if err := pubClient.CheckRedirect(cross, []*http.Request{origin}); err != nil {
		t.Fatalf("unexpected cross-host error: %v", err)
	}
	if cross.Header.Get("Authorization") != "" || cross.Header.Get("Cookie") != "" {
		t.Fatal("expected auth/cookie stripped on cross-host redirect")
	}
	same, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/c", nil)
	same.Header = origin.Header.Clone()
	if err := pubClient.CheckRedirect(same, []*http.Request{origin}); err != nil || same.Header.Get("Authorization") != "Bearer tok" {
		t.Fatalf("same-host redirect err=%v auth=%q", err, same.Header.Get("Authorization"))
	}
	if err := pubClient.CheckRedirect(same, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected max redirects error")
	}
	oauthClient := newSafeOAuthHTTPClient(time.Second)
	if err := oauthClient.CheckRedirect(cross, []*http.Request{origin}); err == nil {
		t.Fatal("expected OAuth cross-host redirect error")
	}
	if err := oauthClient.CheckRedirect(same, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected OAuth max redirects error")
	}

	// ExtractSheetID & ParseFlexibleFloat & NormalizeImageURL & IsBlockedIP edge cases.
	for _, bad := range []string{
		"", "   ", strings.Repeat("a", MaxURLLength+1), "short",
		"https://docs.google.com/spreadsheets/d/bad!id",
		"https://docs.google.com/spreadsheets/d/" + strings.Repeat("a", maxSheetIDLen+1),
		"http://docs.google.com/spreadsheets/d/" + r2SheetID,
		"https://user:pass@docs.google.com/spreadsheets/d/" + r2SheetID,
		"https://docs.google.com:8443/spreadsheets/d/" + r2SheetID,
		"https://evil.com/spreadsheets/d/" + r2SheetID,
		"https://docs.google.com/spreadsheets/d/" + r2SheetID + "\u200b",
	} {
		if _, err := ExtractSheetID(bad); err == nil {
			t.Fatalf("expected ExtractSheetID error for %q", bad)
		}
	}
	if got := NormalizeImageURL("gs://bucketonly"); got != "gs://bucketonly" {
		t.Fatalf("malformed gs:// changed to %q", got)
	}
	if got := NormalizeImageURL("https://www.dropbox.com/home/foo"); got != "https://www.dropbox.com/home/foo" {
		t.Fatalf("non-share dropbox changed to %q", got)
	}
	if got := NormalizeImageURL(`'https://drive.google.com/open?id=1AbCdEfGhIjKlMnOpQr'`); got != "https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQr&sz=w1600" {
		t.Fatalf("drive open=%q", got)
	}
	if !IsBlockedIP(nil) || !IsBlockedIP(net.ParseIP("::ffff:0:10.0.0.1")) || IsBlockedIP(net.ParseIP("::ffff:0:8.8.8.8")) {
		t.Fatal("IsBlockedIP SIIT/nil invariant failed")
	}
	if _, err := ParseFlexibleFloat(strings.Repeat("1", maxFloatInputBytes+1)); err == nil {
		t.Fatal("expected float length error")
	}
	for _, badFloat := range []string{"", "   ", "1_000", "0x10", "NaN", "Inf", "-Inf", "+Inf"} {
		if _, err := ParseFlexibleFloat(badFloat); err == nil {
			t.Fatalf("expected float error for %q", badFloat)
		}
	}
	if v, err := ParseFlexibleFloat("0,123"); err != nil || v != 0.123 {
		t.Fatalf("0,123 -> (%v,%v)", v, err)
	}
	if v, err := ParseFlexibleFloat("1\u202f234\u00a0,5"); err != nil || v != 1234.5 {
		t.Fatalf("narrow nbsp -> (%v,%v)", v, err)
	}
	if got := truncateForErr("abcdef", 3); got != "abc…" {
		t.Fatalf("truncateForErr=%q", got)
	}
}

func TestLoaderR2ConcurrentRaceReadOnlyAndLoaders(t *testing.T) {
	baseQuiz := DemoQuizForLang("en")
	meta, qRows := r2BuildSampleMatrices(20)
	metaCSV := "title,lang\nConcurrent Quiz,en\n"
	qCSV := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"

	var reqCount atomic.Int64
	client := &http.Client{Transport: r2TransportFunc(func(r *http.Request) (*http.Response, error) {
		reqCount.Add(1)
		if strings.Contains(r.URL.Path, "values:batchGet") {
			return r2HTTPResp(r, 200, "application/json", `{"valueRanges":[{"values":[["title"],["OAuth Race"]]},{"values":[["question","option_a","option_b","correct_option"],["Q1","A","B","A"]]}]}`), nil
		}
		if r.URL.Query().Get("sheet") == "Meta" {
			return r2HTTPResp(r, 200, "text/csv", metaCSV), nil
		}
		return r2HTTPResp(r, 200, "text/csv", qCSV), nil
	})}

	var wg sync.WaitGroup
	ctx := context.Background()
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := ParseRows(r2SheetID, meta, qRows); err != nil {
					t.Errorf("ParseRows err=%v", err)
				}
				if _, err := ParseCSV(r2SheetID, strings.NewReader(metaCSV), strings.NewReader(qCSV)); err != nil {
					t.Errorf("ParseCSV err=%v", err)
				}
				_, _ = ExtractSheetID(r2SheetID)
				_ = NormalizeImageURL("gs://bucket/img.png")
				_, _ = ParseFlexibleFloat("1.234,56")
				_ = sanitizeSheetText("\u200bHello\x00World")
				_, _ = NormalizeQuizLang("fr-CA")
				cloned := WithPracticeQuestions(baseQuiz, i%3, "fr")
				if len(baseQuiz.Questions) != 5 || cloned == baseQuiz {
					t.Errorf("WithPracticeQuestions mutated base quiz")
				}
				if (id+i)%4 == 0 {
					if _, err := loadFromURLWithClient(ctx, r2SheetID, "https://docs.google.com", client); err != nil {
						t.Errorf("public load err=%v", err)
					}
					if _, err := loadFromURLWithOAuthClient(ctx, r2SheetID, "tok", "https://sheets.googleapis.com", client); err != nil {
						t.Errorf("oauth load err=%v", err)
					}
				}
			}
		}(g)
	}
	wg.Wait()
	if reqCount.Load() == 0 {
		t.Fatal("expected in-memory transport requests")
	}
}
