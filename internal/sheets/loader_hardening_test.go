package sheets

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func TestIndexHeadersBOMAndInvisibleRunesWithDuplicates(t *testing.T) {
	headers := indexHeaders([]string{
		"\ufeff\ufeff question ",
		"\u200bQUESTION",
		"\u202e option_a",
		"option_b\ufeff",
		"\x00correct_option\u200b",
		"\ufeff\u200b",
	})

	want := map[string]int{
		"question":       0,
		"option_a":       2,
		"option_b":       3,
		"correct_option": 4,
	}
	if len(headers) != len(want) {
		t.Fatalf("headers len = %d, want %d (%v)", len(headers), len(want), headers)
	}
	for k, idx := range want {
		if got, ok := headers[k]; !ok || got != idx {
			t.Fatalf("headers[%q] = (%d, %v), want (%d, true)", k, got, ok, idx)
		}
	}

	spec, err := ParseRows("bom-dup", nil, [][]string{
		{"\ufeff question", "option_a", "option_b", "correct_option", "\u200bquestion"},
		{"First wins?", "Yes", "No", "A", "Duplicate ignored"},
	})
	if err != nil {
		t.Fatalf("ParseRows: %v", err)
	}
	if got := spec.Questions[0].Prompt; got != "First wins?" {
		t.Fatalf("Prompt = %q, want %q", got, "First wins?")
	}
}

func TestParseRowsSanitizedCorrectOptionAndTODO(t *testing.T) {
	spec, err := ParseRows("sanitized-opts", nil, [][]string{
		{"type", "question", "option_a", "option_b", "correct_option"},
		{"mcq", "Q1?", "Red", "Blue", "\ufeff\u200bB\u202e"},
	})
	if err != nil {
		t.Fatalf("expected sanitized correct_option to resolve, got %v", err)
	}
	if spec.Questions[0].CorrectIndex != 1 {
		t.Fatalf("CorrectIndex = %d, want 1", spec.Questions[0].CorrectIndex)
	}

	for _, badAns := range []string{"\u200bTODO", "\ufeff todo later", "\u202eTODO: fill"} {
		_, err := ParseRows("todo-bypass", nil, [][]string{
			{"type", "question", "correct_answer"},
			{"text", "Open?", badAns},
		})
		if err == nil {
			t.Fatalf("expected %q to be rejected as missing/TODO answer", badAns)
		}
	}
}

func TestParseRowsOversizedCellBoundsAndErrTruncation(t *testing.T) {
	huge := strings.Repeat("x", 4096)

	if _, err := ParseFlexibleFloat(strings.Repeat("1", maxFloatInputBytes+1)); err == nil {
		t.Fatal("expected oversized float string to fail")
	}

	// Many empty delimiters must not fail or blow up memory.
	manyPipes := strings.Repeat("|", 5000) + "42" + strings.Repeat("|", 5000)
	spec, err := ParseRows("many-pipes", nil, [][]string{
		{"type", "question", "correct_answer", "tolerance"},
		{"number", "Answer?", manyPipes, "-0.0"},
	})
	if err != nil {
		t.Fatalf("many empty alias delimiters failed: %v", err)
	}
	if len(spec.Questions[0].AcceptedAnswers) != 1 || spec.Questions[0].AcceptedAnswers[0] != "42" {
		t.Fatalf("AcceptedAnswers = %v, want [42]", spec.Questions[0].AcceptedAnswers)
	}
	if math.Signbit(spec.Questions[0].Tolerance) || spec.Questions[0].Tolerance != 0 {
		t.Fatalf("expected normalized +0 tolerance, got %g (signbit=%v)", spec.Questions[0].Tolerance, math.Signbit(spec.Questions[0].Tolerance))
	}

	// Oversized invalid values must produce bounded error strings.
	errCases := []struct {
		name string
		meta [][]string
		qs   [][]string
	}{
		{
			name: "meta lang",
			meta: [][]string{{"lang"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "meta default_time_sec",
			meta: [][]string{{"default_time_sec"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "meta scoring_mode",
			meta: [][]string{{"scoring_mode"}, {huge}},
			qs:   [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
		},
		{
			name: "question type",
			qs:   [][]string{{"type", "question", "correct_answer"}, {huge, "Q?", "A"}},
		},
		{
			name: "question time_sec",
			qs:   [][]string{{"time_sec", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question points_multiplier",
			qs:   [][]string{{"points_multiplier", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question practice",
			qs:   [][]string{{"practice", "question", "option_a", "option_b", "correct_option"}, {huge, "Q?", "A", "B", "A"}},
		},
		{
			name: "question correct_option",
			qs:   [][]string{{"type", "question", "option_a", "option_b", "correct_option"}, {"mcq", "Q?", "A", "B", huge}},
		},
		{
			name: "number correct_answer",
			qs:   [][]string{{"type", "question", "correct_answer"}, {"number", "Q?", strings.Repeat("a", MaxAnswerRunes)}},
		},
		{
			name: "number tolerance",
			qs:   [][]string{{"type", "question", "correct_answer", "tolerance"}, {"number", "Q?", "5", huge}},
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRows("trunc-"+tc.name, tc.meta, tc.qs)
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if utf8.RuneCountInString(err.Error()) > 220 {
				t.Fatalf("error message not bounded (%d runes): %q", utf8.RuneCountInString(err.Error()), err.Error())
			}
			if !strings.Contains(err.Error(), "…") {
				t.Fatalf("expected truncated error ellipsis, got %q", err.Error())
			}
		})
	}

	// validateHTTPSURL rejects unsafe Unicode format runes.
	for _, badURL := range []string{
		"https://example.com/\u200bpath",
		"https://example.com/\u202eexe",
		"https://example.com/\ufeffimg.png",
	} {
		if err := validateHTTPSURL(badURL, true); err == nil {
			t.Fatalf("expected URL with unsafe format rune to be rejected: %q", badURL)
		}
	}
}

func TestFetchTabCSVBytesDetectsBOMPrefixedHTMLAuthGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("\xef\xbb\xbf   <!DOCTYPE html><html><body>Sign in</body></html>"))
	}))
	defer srv.Close()

	_, err := fetchTabCSVBytes(context.Background(), srv.Client(), srv.URL, "sheet-id", "Meta")
	if err != ErrPublicSheetAuthGate {
		t.Fatalf("expected ErrPublicSheetAuthGate for BOM-prefixed HTML, got %v", err)
	}
}

func TestLoaderHardenedBoundsNilAndConcurrentRace(t *testing.T) {
	// ExtractSheetID rejects oversized inputs, oversized IDs, and control/format runes.
	longID := strings.Repeat("a", maxSheetIDLen+1)
	for _, bad := range []string{
		strings.Repeat("a", MaxURLLength+1),
		"https://docs.google.com/spreadsheets/d/" + longID + "/edit",
		longID,
		"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms\u200b/edit",
		"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms\x00",
	} {
		if got, err := ExtractSheetID(bad); err == nil {
			t.Fatalf("ExtractSheetID(%q) succeeded with %q, expected error", truncateForErr(bad, 40), got)
		}
	}

	// readBounded and ParseCSV fail closed on nil reader or negative limit without panicking.
	if _, err := readBounded(nil, MaxCSVBytes); err == nil {
		t.Fatal("expected error for nil reader")
	}
	if _, err := readBounded(strings.NewReader("ok"), -1); err == nil {
		t.Fatal("expected error for negative read limit")
	}
	if _, err := ParseCSV("nil-meta", nil, strings.NewReader("question,correct_answer\nQ?,A\n")); err == nil {
		t.Fatal("expected error for nil metaCSV reader")
	}
	if _, err := ParseCSV("nil-q", strings.NewReader(""), nil); err == nil {
		t.Fatal("expected error for nil questionsCSV reader")
	}

	// ParseFlexibleFloat rejects Go-only underscore separators and hex floats while preserving scientific notation.
	for _, bad := range []string{"1_000", "0x1p2", "0X1.0p0", "1e9999"} {
		if v, err := ParseFlexibleFloat(bad); err == nil {
			t.Fatalf("ParseFlexibleFloat(%q) = %v, expected error", bad, v)
		}
	}
	for _, tc := range []struct {
		in   string
		want float64
	}{
		{"1e6", 1e6},
		{"1.5e-2", 0.015},
	} {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil || math.Abs(got-tc.want) > 1e-12 {
			t.Fatalf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}

	// Concurrent ParseCSV / ExtractSheetID / NormalizeImageURL stress under -race.
	metaCSV := "title,default_time_sec,scoring_mode,lang\nRace Quiz,20,speed,en\n"
	qCSV := "type,question,option_a,option_b,correct_option\nmcq,Q?,A,B,A\n"
	sheetURL := "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit"
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				id, err := ExtractSheetID(sheetURL)
				if err != nil {
					errCh <- err
					return
				}
				if _, err := ParseCSV(id, strings.NewReader(metaCSV), strings.NewReader(qCSV)); err != nil {
					errCh <- err
					return
				}
				_ = NormalizeImageURL("gs://bucket/path/img.png")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent sheets helper failed: %v", err)
	}
}

func TestLoaderDeepCSVRowBoundsFormulaAndURLHardening(t *testing.T) {
	const id = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

	// 1. Anchored ExtractSheetID path and port checks.
	for _, bad := range []string{
		"https://docs.google.com/prefix/spreadsheets/d/" + id + "/edit",
		"https://docs.google.com/spreadsheets/d/" + id + ".evil/edit",
		"https://docs.google.com:8443/spreadsheets/d/" + id + "/edit",
	} {
		if got, err := ExtractSheetID(bad); err == nil {
			t.Fatalf("ExtractSheetID(%q) unexpectedly succeeded with %q", bad, got)
		}
	}
	if got, err := ExtractSheetID("https://docs.google.com:443/spreadsheets/d/" + id + "/edit"); err != nil || got != id {
		t.Fatalf("ExtractSheetID explicit :443 = (%q, %v), want (%q, nil)", got, err, id)
	}

	// 2. Oversized single CSV row rejected cleanly with ErrCSVRowTooLarge.
	hugeRowCSV := "question,option_a,option_b,correct_option,notes\n" +
		"Q?,A,B,A," + strings.Repeat("n", maxCSVRowBytes+1) + "\n"
	if _, err := ParseCSV("huge-row", strings.NewReader(""), strings.NewReader(hugeRowCSV)); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}

	// 3. Row count and column count limits enforced in readCSVRecords.
	var tooManyRows strings.Builder
	tooManyRows.WriteString("question,option_a,option_b,correct_option\n")
	for i := 0; i < maxQuestionsCSVRows; i++ {
		tooManyRows.WriteString("Q?,A,B,A\n")
	}
	if _, err := ParseCSV("too-many-rows", strings.NewReader(""), strings.NewReader(tooManyRows.String())); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows, got %v", err)
	}
	tooManyCols := strings.Repeat("c,", maxCSVColumns+1) + "end\n"
	if _, err := ParseCSV("too-many-cols", strings.NewReader(""), strings.NewReader(tooManyCols)); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("expected ErrTooManyCSVColumns, got %v", err)
	}

	// 4. Malformed CSV (bare quote) rejected cleanly.
	bareQuoteCSV := "question,option_a,option_b,correct_option\nQ\"bad,A,B,A\n"
	if _, err := ParseCSV("bare-quote", strings.NewReader(""), strings.NewReader(bareQuoteCSV)); err == nil {
		t.Fatal("expected bare-quote CSV to fail")
	}

	// 5. Pre-normalization image_url rejects control/format runes even inside query params that url.Values.Encode would escape.
	for _, badImg := range []string{
		"https://drive.google.com/thumbnail?id=abcdefghij1234&sz=w1600\u202e",
		"https://drive.google.com/thumbnail?id=abcdefghij1234&resourcekey=r\r\nk",
		`=IMAGE("https://example.com/pic.png` + "\u200b" + `")`,
		`=IMAGE("http://127.0.0.1/ssrf.png")`,
		`=IMPORTDATA("https://169.254.169.254/latest")`,
		`=IMAGE("https://example.com/pic.png", "` + strings.Repeat("z", MaxURLLength+300) + `")`,
	} {
		_, err := ParseRows("bad-img", nil, [][]string{
			{"question", "option_a", "option_b", "correct_option", "image_url"},
			{"Q?", "A", "B", "A", badImg},
		})
		if err == nil {
			t.Fatalf("expected bad image_url %q to be rejected", truncateForErr(badImg, 48))
		}
	}

	// 6. Multiple leading UTF-8 BOMs before HTML sign-in page still detected as ErrPublicSheetAuthGate.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("\xef\xbb\xbf  \xef\xbb\xbf\n<html><body>Sign in</body></html>"))
	}))
	defer srv.Close()
	if _, err := fetchTabCSVBytes(context.Background(), srv.Client(), srv.URL, "sheet-id", "Questions"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("expected ErrPublicSheetAuthGate for multi-BOM HTML, got %v", err)
	}

	// 7. Concurrent oversized/malformed/formula-prefixed CSV parsing under -race.
	formulaCSV := "question,option_a,option_b,correct_option\n\"=HYPERLINK(\"\"https://example.com\"\",\"\"x\"\")\",+1,-1,A\n"
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := ParseCSV("race-formula", strings.NewReader(""), strings.NewReader(formulaCSV)); err != nil {
					errCh <- err
					return
				}
				if _, err := ParseCSV("race-huge", strings.NewReader(""), strings.NewReader(hugeRowCSV)); !errors.Is(err, ErrCSVRowTooLarge) {
					errCh <- errors.New("expected ErrCSVRowTooLarge concurrently")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent deep CSV test failed: %v", err)
	}
}
