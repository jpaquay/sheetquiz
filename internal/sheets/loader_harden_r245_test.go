package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type r245RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r245RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR245ExtractIDHeadersAndLangEdges(t *testing.T) {
	// Exact length boundaries for raw spreadsheet IDs (20..128).
	id20 := strings.Repeat("a", 20)
	id128 := strings.Repeat("b", maxSheetIDLen)
	id129 := strings.Repeat("c", maxSheetIDLen+1)

	valid := []struct {
		raw  string
		want string
	}{
		{id20, id20},
		{id128, id128},
		{"https://docs.google.com/spreadsheets/u/2/d/" + id20 + "/edit#gid=0", id20},
		{"https://docs.google.com./spreadsheets/d/" + id20 + "/view", id20},
		{"https://sheets.google.com.:443/spreadsheets/d/" + id128, id128},
	}
	for _, tc := range valid {
		got, err := ExtractSheetID(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("ExtractSheetID(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
		}
	}

	// Build URL at exact MaxURLLength (2048) vs 2049.
	urlPrefix := "https://docs.google.com/spreadsheets/d/" + id20 + "/edit?p="
	url2048 := urlPrefix + strings.Repeat("x", MaxURLLength-len(urlPrefix))
	if got, err := ExtractSheetID(url2048); err != nil || got != id20 {
		t.Errorf("ExtractSheetID(len=%d) = (%q, %v), want (%q, nil)", len(url2048), got, err, id20)
	}
	url2049 := url2048 + "x"
	if _, err := ExtractSheetID(url2049); err == nil {
		t.Errorf("ExtractSheetID(len=%d) succeeded, want error", len(url2049))
	}

	invalid := []string{
		"",
		"   ",
		strings.Repeat("a", 19),
		id129,
		"http://docs.google.com/spreadsheets/d/" + id20,
		"https://docs.google.com:8443/spreadsheets/d/" + id20,
		"https://user:pass@docs.google.com/spreadsheets/d/" + id20,
		"https://docs.google.com/spreadsheets/d/" + id129,
		"https://docs.google.com/spreadsheets/d/" + id20 + "\u200b",
		"https://docs.google.com/spreadsheets/d/" + id20 + "\U000e0041",
		"https://docs.google.com/spreadsheets/d/" + id20 + "\x00",
		"https://docs.google.com/spreadsheets/d/" + id20 + "\xff",
	}
	for _, raw := range invalid {
		if got, err := ExtractSheetID(raw); err == nil {
			t.Errorf("ExtractSheetID(%q) = %q, want error", raw, got)
		}
	}

	// NormalizeQuizLang aliases and error truncation.
	langValid := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"  fr-FR ", "fr"},
		{"fr_BE", "fr"},
		{"français", "fr"},
		{"francais", "fr"},
		{"french", "fr"},
		{"en-GB", "en"},
		{"en_US", "en"},
		{"english", "en"},
		{"anglais", "en"},
	}
	for _, tc := range langValid {
		got, err := NormalizeQuizLang(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = (%q, %v), want (%q, nil)", tc.in, got, err, tc.want)
		}
	}
	longLang := strings.Repeat("z", maxErrValueRunes+10)
	if _, err := NormalizeQuizLang(longLang); err == nil || !strings.Contains(err.Error(), "…") {
		t.Errorf("NormalizeQuizLang(long) err = %v, want truncated error containing ellipsis", err)
	}

	// parsePracticeFlag multilingual aliases and invalid error truncation.
	for _, truthy := range []string{"true", "1", "yes", "oui", "y", "o", "vrai", "waar", "ja"} {
		if got, err := parsePracticeFlag(" " + strings.ToUpper(truthy) + " "); err != nil || !got {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want (true, nil)", truthy, got, err)
		}
	}
	for _, falsy := range []string{"", "false", "0", "no", "non", "n", "faux", "onwaar", "nee"} {
		if got, err := parsePracticeFlag(falsy); err != nil || got {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want (false, nil)", falsy, got, err)
		}
	}
	if _, err := parsePracticeFlag(strings.Repeat("q", maxErrValueRunes+5)); err == nil || !strings.Contains(err.Error(), "…") {
		t.Errorf("parsePracticeFlag(long) err = %v, want truncated error", err)
	}

	// indexHeaders caps at maxCSVColumns, ignores empty/unsafe-only cells, keeps first duplicate.
	hdr := make([]string, maxCSVColumns+5)
	hdr[0] = "Question"
	hdr[1] = "\u200b\u202e"
	hdr[2] = "QUESTION"
	hdr[maxCSVColumns-1] = "last_ok"
	hdr[maxCSVColumns] = "beyond_cap"
	idx := indexHeaders(hdr)
	if idx["question"] != 0 {
		t.Errorf("idx[question] = %d, want 0 (first occurrence)", idx["question"])
	}
	if idx["last_ok"] != maxCSVColumns-1 {
		t.Errorf("idx[last_ok] = %d, want %d", idx["last_ok"], maxCSVColumns-1)
	}
	if _, ok := idx["beyond_cap"]; ok {
		t.Errorf("expected column past maxCSVColumns to be ignored")
	}
	if _, ok := idx[""]; ok {
		t.Errorf("expected empty header key to be skipped")
	}
}

func TestSheetsHardenR245ParseRowsBoundariesAndSanitize(t *testing.T) {
	// sanitizeSheetText keeps ZWJ/ZWNJ and valid 3-byte U+FFFD, strips raw invalid bytes, controls, bidi, and Unicode Tags.
	raw := " \u00ad\u202eA\u200dB\u200cC\x00\x07\U000e0041\xff\ufffd\tD\n "
	got := sanitizeSheetText(raw)
	want := "A\u200dB\u200cC\ufffd\tD"
	if got != want {
		t.Errorf("sanitizeSheetText = %q, want %q", got, want)
	}

	// resolveMCQCorrectIndex: numeric choices, prefixes, punctuation, text fallback, and out-of-range.
	opts := []indexedOpt{
		{letter: 'A', text: "Alpha"},
		{letter: 'B', text: "Beta"},
		{letter: 'C', text: "Gamma"},
	}
	resCases := []struct {
		raw  string
		want int
	}{
		{"", -1},
		{"1", 0},
		{"2.", 1},
		{"3)", 2},
		{"4", -1}, // out of range for 3 options
		{"option b:", 1},
		{"choix c)", 2},
		{"choice a.", 0},
		{"  gamma  ", 2},
		{"unknown", -1},
	}
	for _, tc := range resCases {
		if idx := resolveMCQCorrectIndex(tc.raw, opts); idx != tc.want {
			t.Errorf("resolveMCQCorrectIndex(%q) = %d, want %d", tc.raw, idx, tc.want)
		}
	}

	baseMeta := [][]string{{"title", "default_time_sec", "scoring_mode"}, {"R245 Title", "20", "standard"}}
	baseHdr := []string{"type", "question", "option_a", "option_b", "correct_option", "correct_answer", "time_sec", "image_url", "image_alt", "explanation", "points_multiplier", "tolerance"}

	// MaxQuestions (200) allowed; 201 rejected.
	rows200 := make([][]string, 0, MaxQuestions+2)
	rows200 = append(rows200, baseHdr)
	for i := 0; i < MaxQuestions; i++ {
		rows200 = append(rows200, []string{"mcq", fmt.Sprintf("Q%d?", i), "Yes", "No", "A", "", "", "", "", "", "", ""})
	}
	spec200, err := ParseRows("sheet-r245-maxq", baseMeta, rows200)
	if err != nil || len(spec200.Questions) != MaxQuestions {
		t.Fatalf("ParseRows(200) = (len=%d, err=%v), want (%d, nil)", func() int {
			if spec200 == nil {
				return -1
			}
			return len(spec200.Questions)
		}(), err, MaxQuestions)
	}
	rows201 := append(rows200, []string{"mcq", "Q201?", "Yes", "No", "A", "", "", "", "", "", "", ""})
	if _, err := ParseRows("sheet-r245-maxq", baseMeta, rows201); err == nil {
		t.Errorf("ParseRows(201) succeeded, want max questions error")
	}

	// Reject boundary violations across Meta and Questions.
	if _, err := ParseRows("s", [][]string{{"title"}, {strings.Repeat("t", MaxTitleRunes+1)}}, rows200[:2]); err == nil {
		t.Errorf("expected Meta title length error")
	}
	for _, badTime := range []string{"4", "301", "abc"} {
		if _, err := ParseRows("s", [][]string{{"default_time_sec"}, {badTime}}, rows200[:2]); err == nil {
			t.Errorf("expected default_time_sec %q error", badTime)
		}
	}

	badRows := []struct {
		name string
		row  []string
	}{
		{"prompt_len", []string{"mcq", strings.Repeat("p", MaxPromptRunes+1), "A", "B", "A", "", "", "", "", "", "", ""}},
		{"option_len", []string{"mcq", "Q?", strings.Repeat("o", MaxOptionRunes+1), "B", "A", "", "", "", "", "", "", ""}},
		{"time_low", []string{"mcq", "Q?", "A", "B", "A", "", "4", "", "", "", "", ""}},
		{"time_high", []string{"mcq", "Q?", "A", "B", "A", "", "301", "", "", "", "", ""}},
		{"img_unsafe_rune", []string{"mcq", "Q?", "A", "B", "A", "", "", "https://example.com/a\u200b.png", "", "", "", ""}},
		{"img_bad_gs", []string{"mcq", "Q?", "A", "B", "A", "", "", "gs://bucket-only/", "", "", "", ""}},
		{"img_alt_len", []string{"mcq", "Q?", "A", "B", "A", "", "", "", strings.Repeat("a", MaxImageAltRunes+1), "", "", ""}},
		{"explanation_len", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", strings.Repeat("e", MaxExplanationRunes+1), "", ""}},
		{"mult_zero", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", "", "0", ""}},
		{"mult_neg", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", "", "-1", ""}},
		{"mult_over", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", "", "10.01", ""}},
		{"mult_nan", []string{"mcq", "Q?", "A", "B", "A", "", "", "", "", "", "NaN", ""}},
		{"ans_todo", []string{"text", "Q?", "", "", "", "TODO: fill later", "", "", "", "", "", ""}},
		{"ans_empty_pipes", []string{"text", "Q?", "", "", "", "\u200b|\u200b", "", "", "", "", "", ""}},
		{"ans_len", []string{"text", "Q?", "", "", "", strings.Repeat("a", MaxAnswerRunes+1), "", "", "", "", "", ""}},
		{"ans_aliases_over", []string{"text", "Q?", "", "", "", strings.TrimSuffix(strings.Repeat("x|", MaxAnswerAliases+1), "|"), "", "", "", "", "", ""}},
		{"num_non_numeric", []string{"number", "Q?", "", "", "", "abc", "", "", "", "", "", ""}},
		{"num_neg_tol", []string{"number", "Q?", "", "", "", "42", "", "", "", "", "", "-0.5"}},
		{"unsupported_type", []string{"essay", "Q?", "", "", "", "ans", "", "", "", "", "", ""}},
		{"mcq_one_opt", []string{"mcq", "Q?", "OnlyOne", "", "A", "", "", "", "", "", "", ""}},
	}
	for _, tc := range badRows {
		_, err := ParseRows("sheet-r245-bad", baseMeta, [][]string{baseHdr, tc.row})
		if err == nil {
			t.Errorf("%s: expected error from ParseRows, got nil", tc.name)
		}
	}
}

func TestSheetsHardenR245OAuthNoMetaTabAndErrorMatrix(t *testing.T) {
	sheetID := strings.Repeat("S", 24)
	sheetURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	// Spreadsheet without Meta tab, single-quote in Questions tab name -> quoteSheetRange escaping + title fallback.
	var capturedRanges []string
	mux := http.NewServeMux()
	mux.HandleFunc("/v4/spreadsheets/"+sheetID+"/values:batchGet", func(w http.ResponseWriter, r *http.Request) {
		ranges := r.URL.Query()["ranges"]
		if len(ranges) == 2 && ranges[0] == "Meta" && ranges[1] == "Questions" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range"}}`))
			return
		}
		capturedRanges = append([]string(nil), ranges...)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"valueRanges": []map[string]any{
				{
					"range": "'Team''s Quiz'!A1:E2",
					"values": [][]any{
						{"question", "option_a", "option_b", "correct_option", "time_sec"},
						{"Pick one?", "One", "Two", "B", float64(15)},
					},
				},
			},
		})
	})
	mux.HandleFunc("/v4/spreadsheets/"+sheetID, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"properties": map[string]any{"title": "Fallback Title R245"},
			"sheets": []map[string]any{
				{"properties": map[string]any{"title": "Team's Quiz"}},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	spec, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "dummy-oauth-tok-r245", srv.URL)
	if err != nil {
		t.Fatalf("LoadFromURLWithOAuthAndBase failed: %v", err)
	}
	if len(capturedRanges) != 1 || capturedRanges[0] != "'Team''s Quiz'" {
		t.Errorf("capturedRanges = %v, want ['Team''s Quiz']", capturedRanges)
	}
	if spec.Title != "Fallback Title R245" || len(spec.Questions) != 1 || spec.Questions[0].CorrectIndex != 1 {
		t.Errorf("unexpected spec: %+v", spec)
	}

	// nil context + invalid bearer tokens.
	for _, badTok := range []string{"", "tok with space", "tok\rinj", "tok\ninj", "tok\x7f", "tok\u00e9"} {
		if _, err := loadFromURLWithOAuthClient(nil, sheetURL, badTok, srv.URL, srv.Client()); !errors.Is(err, ErrOAuthTokenExpired) {
			t.Errorf("bad token %q: err = %v, want ErrOAuthTokenExpired", badTok, err)
		}
	}

	// Direct status responses: 400 FAILED_PRECONDITION, 404, 502, <2 valueRanges.
	statusCases := []struct {
		name string
		code int
		body string
		want string
	}{
		{"failed_precondition", http.StatusBadRequest, `{"error":{"status":"FAILED_PRECONDITION"}}`, "not a native Google Sheet"},
		{"not_found", http.StatusNotFound, "", "not found"},
		{"bad_gateway", http.StatusBadGateway, "", "status 502"},
		{"missing_ranges", http.StatusOK, `{"valueRanges":[{"values":[]}]}`, "missing Meta or Questions"},
	}
	for _, tc := range statusCases {
		client := &http.Client{
			Transport: r245RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.WriteHeader(tc.code)
				_, _ = rec.WriteString(tc.body)
				return rec.Result(), nil
			}),
		}
		_, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-tok-r245", "https://sheets.example.com", client)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.want)
		}
	}

	// resolveOAuthTabsAndFetch error matrix: metadata 401/403/500/bad JSON/empty titles, batch 401/403/500/missing range.
	resolveCases := []struct {
		name      string
		metaCode  int
		metaBody  string
		batchCode int
		batchBody string
		wantErr   error
		wantSub   string
	}{
		{"meta_401", http.StatusUnauthorized, "", 0, "", ErrOAuthTokenExpired, ""},
		{"meta_403", http.StatusForbidden, "", 0, "", ErrSheetForbidden, ""},
		{"meta_500", http.StatusInternalServerError, "", 0, "", nil, "rejected request"},
		{"meta_bad_json", http.StatusOK, "{not-json", 0, "", nil, "decode spreadsheet metadata"},
		{"meta_empty_tabs", http.StatusOK, `{"sheets":[{"properties":{"title":"  "}}]}`, 0, "", nil, "Questions' tab exists"},
		{"batch_401", http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`, http.StatusUnauthorized, "", ErrOAuthTokenExpired, ""},
		{"batch_403", http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`, http.StatusForbidden, "", ErrSheetForbidden, ""},
		{"batch_500", http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`, http.StatusInternalServerError, "", nil, "status 500"},
		{"batch_empty_vr", http.StatusOK, `{"sheets":[{"properties":{"title":"Questions"}}]}`, http.StatusOK, `{"valueRanges":[]}`, nil, "missing Questions range"},
		{"batch_meta_missing_vr", http.StatusOK, `{"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`, http.StatusOK, `{"valueRanges":[{"values":[]}]}`, nil, "missing Meta or Questions range"},
	}
	for _, tc := range resolveCases {
		callIdx := 0
		client := &http.Client{
			Transport: r245RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				callIdx++
				rec := httptest.NewRecorder()
				if callIdx == 1 {
					rec.WriteHeader(tc.metaCode)
					_, _ = rec.WriteString(tc.metaBody)
				} else {
					rec.WriteHeader(tc.batchCode)
					_, _ = rec.WriteString(tc.batchBody)
				}
				return rec.Result(), nil
			}),
		}
		_, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://sheets.example.com", sheetID, "dummy-tok-r245")
		if err == nil {
			t.Errorf("%s: expected error, got nil", tc.name)
			continue
		}
		if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
		}
		if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("%s: err = %v, want substring %q", tc.name, err, tc.wantSub)
		}
	}

	// anyMatrixToStringsBounded handles nil, string, float64, bool, default int, and row byte limit.
	rows, err := anyMatrixToStringsBounded([][]any{{nil, "ok", float64(3.5), true, 7}}, 64)
	if err != nil {
		t.Fatalf("anyMatrixToStringsBounded failed: %v", err)
	}
	wantRow := []string{"", "ok", "3.5", "true", "7"}
	if strings.Join(rows[0], "|") != strings.Join(wantRow, "|") {
		t.Errorf("rows[0] = %v, want %v", rows[0], wantRow)
	}
	if _, err := anyMatrixToStringsBounded([][]any{{strings.Repeat("x", 10)}}, 9); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Errorf("expected ErrCSVRowTooLarge, got %v", err)
	}
}

func TestSheetsHardenR245ReadBoundedPracticeAndNormalizeImage(t *testing.T) {
	if _, err := readBounded(nil, 10); err == nil {
		t.Errorf("readBounded(nil) expected error")
	}
	if _, err := readBounded(strings.NewReader("a"), -1); err == nil {
		t.Errorf("readBounded(negative) expected error")
	}
	if _, err := readBounded(strings.NewReader("a"), math.MaxInt64); err == nil {
		t.Errorf("readBounded(MaxInt64) expected error")
	}
	if got, err := readBounded(strings.NewReader("abcd"), 4); err != nil || string(got) != "abcd" {
		t.Errorf("readBounded(exact) = (%q, %v), want (abcd, nil)", got, err)
	}
	if _, err := readBounded(strings.NewReader("abcde"), 4); !errors.Is(err, ErrCSVTooLarge) {
		t.Errorf("readBounded(over) err = %v, want ErrCSVTooLarge", err)
	}

	// WithPracticeQuestions: nil, clamping, lang fallback, open vs MCQ-only 2nd question, immutability.
	if WithPracticeQuestions(nil, 2, "fr") != nil {
		t.Errorf("WithPracticeQuestions(nil) should return nil")
	}
	mcqOnly := &QuizSpec{
		SheetID: "s1",
		Title:   "MCQ Only",
		Lang:    "fr",
		Questions: []QuestionSpec{
			{Index: 0, Type: QuestionTypeMCQ, Prompt: "Orig?", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	}
	clampedZero := WithPracticeQuestions(mcqOnly, -3, "")
	if len(clampedZero.Questions) != 1 || clampedZero.Questions[0].Practice {
		t.Errorf("negative count should clamp to 0: %+v", clampedZero.Questions)
	}
	clampedTwo := WithPracticeQuestions(mcqOnly, 9, "")
	if len(clampedTwo.Questions) != 3 || !clampedTwo.Questions[0].Practice || !clampedTwo.Questions[1].Practice {
		t.Fatalf("count 9 should clamp to 2: len=%d", len(clampedTwo.Questions))
	}
	if clampedTwo.Questions[1].Type != QuestionTypeMCQ || !strings.Contains(clampedTwo.Questions[0].Prompt, "Échauffement") {
		t.Errorf("expected FR MCQ 2nd warm-up, got %+v", clampedTwo.Questions[1])
	}
	if clampedTwo.Questions[2].Index != 2 || mcqOnly.Questions[0].Index != 0 {
		t.Errorf("expected re-indexed clone without mutating original: clone=%d orig=%d", clampedTwo.Questions[2].Index, mcqOnly.Questions[0].Index)
	}
	withOpen := &QuizSpec{
		SheetID: "s2",
		Questions: []QuestionSpec{
			{Index: 0, Type: QuestionTypeText, Prompt: "Open?", AcceptedAnswers: []string{"ok"}, CorrectAnswer: "ok", TimeSec: 15},
		},
	}
	clonedOpen := WithPracticeQuestions(withOpen, 2, "")
	if len(clonedOpen.Questions) != 3 || clonedOpen.Questions[1].Type != QuestionTypeNumber || !strings.Contains(clonedOpen.Questions[0].Prompt, "Warm-up") {
		t.Errorf("expected EN number 2nd warm-up when open question present, got %+v", clonedOpen.Questions)
	}

	// NormalizeImageURL edge cases.
	signedGCS := "https://storage.googleapis.com/bucket/img.png?X-Goog-Signature=deadbeef&X-Goog-Algorithm=GOOG4-RSA-SHA256"
	signedConsole := "https://storage.cloud.google.com/bucket/img.png?Signature=deadbeef"
	imgCases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"<https://cdn.example.com/a.png>", "https://cdn.example.com/a.png"},
		{`=IMAGE('https://cdn.example.com/b.png', 4, 100, 200)`, "https://cdn.example.com/b.png"},
		{"gs://my-bucket/dir/pic.png", "https://storage.googleapis.com/my-bucket/dir/pic.png"},
		{"gs:///no-bucket.png", "gs:///no-bucket.png"},
		{signedGCS, signedGCS},
		{signedConsole, signedConsole},
		{"http://storage.cloud.google.com/b/k.png?authuser=1&alt=media", "https://storage.googleapis.com/b/k.png?alt=media"},
		{"https://drive.google.com/thumbnail?id=1234567890abc&sz=w800&resourcekey=rk-test", "https://drive.google.com/thumbnail?id=1234567890abc&resourcekey=rk-test&sz=w800"},
		{"https://www.dropbox.com/scl/fi/abcdef12345/pic.png?dl=0&rlkey=tok", "https://www.dropbox.com/scl/fi/abcdef12345/pic.png?raw=1&rlkey=tok"},
	}
	for _, tc := range imgCases {
		if got := NormalizeImageURL(tc.in); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSheetsHardenR245IsBlockedIPAndSafeDialEdgeCases(t *testing.T) {
	blocked := []string{
		"100.64.0.1", "0.1.2.3", "169.254.169.254", "192.0.0.1",
		"192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "240.0.0.1",
		"fc00::1", "fec0::1", "64:ff9b::1", "64:ff9b:1::1",
		"::192.0.2.1", "::ffff:0:192.0.2.1",
		"100::1", "2001:db8::1", "2001:2::1", "2002:c000:0201::1", "2001::1",
	}
	if !IsBlockedIP(nil) {
		t.Errorf("IsBlockedIP(nil) = false, want true")
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("failed to parse IP %q", s)
		}
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%s) = false, want true", s)
		}
	}
	allowed := []string{"1.1.1.1", "8.8.8.8", "::ffff:0:1.1.1.1", "2606:4700:4700::1111"}
	for _, s := range allowed {
		if IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedIP(%s) = true, want false", s)
		}
	}

	// safeDialWithDeps: zone ID, blocked trailing-dot host, empty lookup, cancel mid-fallback.
	noopDial := func(context.Context, string, string) (net.Conn, error) {
		t.Fatalf("dial should not be called")
		return nil, nil
	}
	for _, addr := range []string{"[fe80::1%25eth0]:443", "service.internal.:443", "api.cluster.svc.:443", "metadata.goog.:80"} {
		if _, err := safeDialWithDeps(nil, "tcp", addr, func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
		}, noopDial); err == nil {
			t.Errorf("safeDialWithDeps(%q) expected block error", addr)
		}
	}
	if _, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, nil
	}, noopDial); err == nil {
		t.Errorf("safeDialWithDeps(empty DNS) expected error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	dialCalls := 0
	_, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("1.1.1.1")},
			{IP: net.ParseIP("8.8.8.8")},
		}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		dialCalls++
		cancel()
		return nil, errors.New("dial failed")
	})
	if !errors.Is(err, context.Canceled) || dialCalls != 1 {
		t.Errorf("expected cancel stop after 1 dial attempt, got err=%v calls=%d", err, dialCalls)
	}

	// Redirect policy: cross-port strips auth headers; redirect #5 blocked.
	client := NewSafeHTTPClient(5 * time.Second)
	uOrig, _ := url.Parse("https://public.example.com/start")
	uDiffPort, _ := url.Parse("https://public.example.com:8443/next")
	req := httptest.NewRequest(http.MethodGet, uDiffPort.String(), nil)
	req.Header.Set("Authorization", "Bearer dummy-r245")
	req.Header.Set("Proxy-Authorization", "Basic dummy-r245")
	req.Header.Set("Cookie", "sid=dummy")
	origReq := httptest.NewRequest(http.MethodGet, uOrig.String(), nil)
	if err := client.CheckRedirect(req, []*http.Request{origReq}); err != nil {
		t.Fatalf("unexpected CheckRedirect error: %v", err)
	}
	for _, h := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
		if req.Header.Get(h) != "" {
			t.Errorf("expected %s header stripped on cross-port redirect", h)
		}
	}
	if err := client.CheckRedirect(req, make([]*http.Request, 5)); err == nil {
		t.Errorf("expected error after 5 redirects")
	}

	// fetchTabCSVBytes strips repeated UTF-8 BOMs and whitespace before HTML auth gate.
	htmlClient := &http.Client{
		Transport: r245RoundTripFunc(func(req *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "text/csv")
			_, _ = rec.WriteString(" \xef\xbb\xbf \xef\xbb\xbf\n  <HTML><BODY>Sign in</BODY></HTML>")
			return rec.Result(), nil
		}),
	}
	if _, err := fetchTabCSVBytes(context.Background(), htmlClient, "https://docs.example.com", "sheet123456789012345", "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Errorf("expected ErrPublicSheetAuthGate for multi-BOM HTML, got %v", err)
	}
}

func TestSheetsHardenR245ConcurrentRace(t *testing.T) {
	metaCSV := "title,default_time_sec,scoring_mode,lang\nRace Quiz R245,15,speed,en\n"
	qCSV := "type,question,option_a,option_b,correct_option,correct_answer\n" +
		"mcq,Q1?,Alpha,Beta,B,\n" +
		"number,Q2?,,,,42|42.0\n"
	sheetID := strings.Repeat("R", 22)

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				spec, err := ParseCSV(sheetID, bytes.NewBufferString(metaCSV), bytes.NewBufferString(qCSV))
				if err != nil {
					t.Errorf("g%d ParseCSV: %v", id, err)
					return
				}
				cloned := WithPracticeQuestions(spec, (id+i)%3, "")
				if cloned == nil || len(cloned.Questions) < 2 {
					t.Errorf("g%d WithPracticeQuestions invalid", id)
					return
				}
				if _, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"); err != nil {
					t.Errorf("g%d ExtractSheetID: %v", id, err)
					return
				}
				_ = NormalizeImageURL("gs://bucket/path/img.png")
				_ = IsBlockedIP(net.ParseIP("203.0.113.10"))
				_ = IsBlockedIP(net.ParseIP("1.1.1.1"))
				_, _ = safeDialWithDeps(context.Background(), "tcp", "example.com:443",
					func(context.Context, string) ([]net.IPAddr, error) {
						return []net.IPAddr{{IP: net.ParseIP("203.0.113.5")}}, nil
					},
					func(context.Context, string, string) (net.Conn, error) { return nil, nil },
				)
			}
		}(g)
	}
	wg.Wait()
}
