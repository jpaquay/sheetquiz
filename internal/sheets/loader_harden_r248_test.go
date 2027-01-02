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

type r248RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r248RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR248FlexibleFloatGroupingAndDigits(t *testing.T) {
	valid := []struct {
		in   string
		want float64
	}{
		{"0", 0},
		{"+0", 0},
		{"-0", 0},
		{"0,123", 0.123},
		{"-0,123", -0.123},
		{"+3,14", 3.14},
		{"1,234,567", 1234567},
		{"1.234.567", 1234567},
		{"+1,234.56", 1234.56},
		{"-1.234,56", -1234.56},
		{"1 234,56", 1234.56},
		{"1\u00a0234\u202f567", 1234567},
		{"1234,567", 1234.567},
		{"1,23", 1.23},
		{strings.Repeat("0", maxFloatInputBytes-1) + "5", 5},
	}
	for _, tc := range valid {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil {
			t.Errorf("ParseFlexibleFloat(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"\u00a0\u202f",
		"+",
		"-",
		"1_000",
		"0x10",
		"0X1p2",
		"NaN",
		"Inf",
		"+Inf",
		"-Inf",
		"infinity",
		"1.2.3",
		"1,2,3",
		strings.Repeat("0", maxFloatInputBytes) + "5",
	}
	for _, raw := range invalid {
		if got, err := ParseFlexibleFloat(raw); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want error", raw, got)
		}
	}

	// isThousandsGrouping & allASCIIDigits edge cases.
	if isThousandsGrouping(nil) || isThousandsGrouping([]string{"123"}) || isThousandsGrouping([]string{"0", "123"}) {
		t.Errorf("expected false for nil, single, or leading-zero grouping")
	}
	if isThousandsGrouping([]string{"1234", "567"}) || isThousandsGrouping([]string{"1", "23"}) || isThousandsGrouping([]string{"1", "2a3"}) {
		t.Errorf("expected false for invalid group widths or non-digits")
	}
	if isThousandsGrouping([]string{"１", "２３４"}) {
		t.Errorf("expected false for fullwidth digits")
	}
	if !isThousandsGrouping([]string{"12", "345", "678"}) {
		t.Errorf("expected true for valid 3-digit grouping")
	}
	if allASCIIDigits("") || allASCIIDigits("12a") || allASCIIDigits("１２") || !allASCIIDigits("0123456789") {
		t.Errorf("allASCIIDigits check failed")
	}
}

func TestSheetsHardenR248ParseCSVBoundsAndErrors(t *testing.T) {
	sheetID := strings.Repeat("C", 22)
	metaOK := "title\nQuiz R248\n"
	qOK := "question,option_a,option_b,correct_option\nQ1?,A,B,A\n"

	// nil readers and malformed CSV quotes.
	if _, err := ParseCSV(sheetID, nil, strings.NewReader(qOK)); err == nil {
		t.Errorf("expected error for nil meta reader")
	}
	if _, err := ParseCSV(sheetID, strings.NewReader(metaOK), nil); err == nil {
		t.Errorf("expected error for nil questions reader")
	}
	if _, err := ParseCSV(sheetID, strings.NewReader("\"unclosed"), strings.NewReader(qOK)); err == nil {
		t.Errorf("expected error for malformed Meta CSV")
	}
	if _, err := ParseCSV(sheetID, strings.NewReader(metaOK), strings.NewReader("\"unclosed")); err == nil {
		t.Errorf("expected error for malformed Questions CSV")
	}

	// Oversized Meta CSV stream (> MaxCSVBytes).
	bigMeta := bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
	if _, err := ParseCSV(sheetID, bigMeta, strings.NewReader(qOK)); !errors.Is(err, ErrCSVTooLarge) {
		t.Errorf("expected ErrCSVTooLarge for oversized Meta CSV, got %v", err)
	}

	// Exact maxMetaCSVRows (100) vs 101.
	meta100 := "title\n" + strings.Repeat("x\n", maxMetaCSVRows-1)
	if _, err := ParseCSV(sheetID, strings.NewReader(meta100), strings.NewReader(qOK)); err != nil {
		t.Errorf("exact maxMetaCSVRows failed: %v", err)
	}
	meta101 := meta100 + "overflow\n"
	if _, err := ParseCSV(sheetID, strings.NewReader(meta101), strings.NewReader(qOK)); !errors.Is(err, ErrTooManyCSVRows) {
		t.Errorf("expected ErrTooManyCSVRows for 101 meta rows, got %v", err)
	}

	// Exact maxCSVColumns (256) vs 257.
	cols256 := "question,option_a,option_b,correct_option" + strings.Repeat(",c", maxCSVColumns-4)
	qCols256 := cols256 + "\nQ?,A,B,A\n"
	if _, err := ParseCSV(sheetID, strings.NewReader(metaOK), strings.NewReader(qCols256)); err != nil {
		t.Errorf("exact maxCSVColumns failed: %v", err)
	}
	qCols257 := cols256 + ",extra\nQ?,A,B,A\n"
	if _, err := ParseCSV(sheetID, strings.NewReader(metaOK), strings.NewReader(qCols257)); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Errorf("expected ErrTooManyCSVColumns for 257 columns, got %v", err)
	}

	// Row byte sum exact maxCSVRowBytes vs +1.
	if _, err := readCSVRecords([]byte(strings.Repeat("a", maxCSVRowBytes)), 10); err != nil {
		t.Errorf("readCSVRecords exact maxCSVRowBytes failed: %v", err)
	}
	if _, err := readCSVRecords([]byte(strings.Repeat("a", maxCSVRowBytes+1)), 10); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Errorf("expected ErrCSVRowTooLarge for maxCSVRowBytes+1, got %v", err)
	}

	// Exact maxQuestionsCSVRows (2000) vs 2001.
	var qRows2000 [][]string
	qRows2000 = append(qRows2000, []string{"question", "option_a", "option_b", "correct_option"})
	for i := 0; i < maxQuestionsCSVRows-1; i++ {
		if i == 0 {
			qRows2000 = append(qRows2000, []string{"Only valid?", "A", "B", "A"})
		} else {
			qRows2000 = append(qRows2000, []string{"", "", "", ""})
		}
	}
	if _, err := ParseRows(sheetID, nil, qRows2000); err != nil {
		t.Errorf("exact maxQuestionsCSVRows failed: %v", err)
	}
	qRows2001 := append(qRows2000, []string{"", "", "", ""})
	if _, err := ParseRows(sheetID, nil, qRows2001); !errors.Is(err, ErrTooManyCSVRows) {
		t.Errorf("expected ErrTooManyCSVRows for 2001 question rows, got %v", err)
	}
}

func TestSheetsHardenR248ParseRowsAliasesSparseOptionsAndMeta(t *testing.T) {
	// Empty/single-row Meta applies defaults; vitesse -> speed; language fallback.
	qMinimal := [][]string{
		{"question", "correct_answer"},
		{"Open Q?", "answer one"},
	}
	defSpec, err := ParseRows("s-def", nil, qMinimal)
	if err != nil {
		t.Fatalf("ParseRows default meta failed: %v", err)
	}
	if defSpec.Title != "Untitled Quiz" || defSpec.DefaultTimeSec != 20 || defSpec.ScoringMode != "speed" || defSpec.Lang != "" {
		t.Errorf("unexpected default meta: %+v", defSpec)
	}

	metaVitesse := [][]string{
		{"title", "default_time_sec", "scoring_mode", "language", "webhook_url"},
		{"FR Quiz", "5", "vitesse", "fr", "https://hooks.example.com/quiz"},
	}
	metaSpec, err := ParseRows("s-meta", metaVitesse, qMinimal)
	if err != nil {
		t.Fatalf("ParseRows meta vitesse failed: %v", err)
	}
	if metaSpec.DefaultTimeSec != 5 || metaSpec.ScoringMode != "speed" || metaSpec.Lang != "fr" || metaSpec.WebhookURL != "https://hooks.example.com/quiz" {
		t.Errorf("unexpected metaSpec: %+v", metaSpec)
	}

	// Default time upper bound 300 and invalid scoring_mode error truncation.
	if _, err := ParseRows("s-t300", [][]string{{"default_time_sec", "scoring_mode"}, {"300", "STANDARD"}}, qMinimal); err != nil {
		t.Errorf("expected default_time_sec=300 and STANDARD scoring_mode valid, got %v", err)
	}
	badMode := strings.Repeat("m", maxErrValueRunes+5)
	if _, err := ParseRows("s-badmode", [][]string{{"scoring_mode"}, {badMode}}, qMinimal); err == nil || !strings.Contains(err.Error(), "…") {
		t.Errorf("expected truncated scoring_mode error, got %v", err)
	}
	for _, badWH := range []string{"http://hooks.example.com/a", "https://127.0.0.1/hook", "https://user:pass@hooks.example.com/a", "https://2130706433/hook"} {
		if _, err := ParseRows("s-wh", [][]string{{"webhook_url"}, {badWH}}, qMinimal); err == nil {
			t.Errorf("expected webhook_url %q rejected", badWH)
		}
	}

	// Required columns, <2 rows, and all-blank prompts.
	if _, err := ParseRows("s-err", nil, [][]string{{"question", "correct_answer"}}); err == nil {
		t.Errorf("expected error for <2 question rows")
	}
	if _, err := ParseRows("s-err", nil, [][]string{{"prompt", "correct_answer"}, {"Q?", "A"}}); err == nil {
		t.Errorf("expected error for missing 'question' column")
	}
	if _, err := ParseRows("s-err", nil, [][]string{{"question", "option_a"}, {"Q?", "A"}}); err == nil {
		t.Errorf("expected error for missing correct_option/correct_answer column")
	}
	if _, err := ParseRows("s-err", nil, [][]string{{"question", "correct_answer"}, {"   ", "A"}}); err == nil || !strings.Contains(err.Error(), "no valid questions") {
		t.Errorf("expected no valid questions error, got %v", err)
	}

	// Sparse MCQ options (A and C populated, B empty): C maps to index 1, B is invalid.
	sparseHdr := []string{"type", "question", "option_a", "option_b", "option_c", "correct_option", "correct_answer", "points_multiplier", "tolerance", "time_sec", "dry_run", "warmup", "essai"}
	sparseOK := [][]string{
		sparseHdr,
		{"", "", "", "", "", "", "", "", "", "", "", "", ""}, // skipped blank row
		{"qcm", "Sparse MCQ?", "OptA", "", "OptC", "C", "", "10", "", "300", "oui", "", ""},
		{"", "Auto MCQ?", "First", "Second", "", "", "B", "0.001", "", "5", "", "yes", ""},
		{"texte", "Text alias?", "", "", "", "fallback | | second |", "", "", "", "", "", "", "vrai"},
		{"nombre", "Num neg zero?", "", "", "", "", "3,14 | 3.14", "", "-0.0", "", "", "", ""},
		{"short_text", "Max aliases?", "", "", "", "", strings.TrimSuffix(strings.Repeat("a|", MaxAnswerAliases), "|"), "", "", "", "", "", ""},
	}
	spec, err := ParseRows("s-sparse", nil, sparseOK)
	if err != nil {
		t.Fatalf("ParseRows sparse/aliases failed: %v", err)
	}
	if len(spec.Questions) != 5 {
		t.Fatalf("got %d questions, want 5", len(spec.Questions))
	}
	if spec.Questions[0].Index != 0 || spec.Questions[0].CorrectIndex != 1 || !spec.Questions[0].Practice || spec.Questions[0].PointsMultiplier != 10 || spec.Questions[0].TimeSec != 300 {
		t.Errorf("sparse MCQ mismatch: %+v", spec.Questions[0])
	}
	if spec.Questions[1].Type != QuestionTypeMCQ || spec.Questions[1].CorrectIndex != 1 || !spec.Questions[1].Practice || spec.Questions[1].TimeSec != 5 {
		t.Errorf("auto MCQ mismatch: %+v", spec.Questions[1])
	}
	if spec.Questions[2].Type != QuestionTypeText || strings.Join(spec.Questions[2].AcceptedAnswers, ",") != "fallback,second" || !spec.Questions[2].Practice {
		t.Errorf("text alias mismatch: %+v", spec.Questions[2])
	}
	if spec.Questions[3].Type != QuestionTypeNumber || spec.Questions[3].Tolerance != 0 || math.Signbit(spec.Questions[3].Tolerance) {
		t.Errorf("number -0.0 normalization mismatch: tol=%v signbit=%v", spec.Questions[3].Tolerance, math.Signbit(spec.Questions[3].Tolerance))
	}
	if len(spec.Questions[4].AcceptedAnswers) != MaxAnswerAliases {
		t.Errorf("got %d aliases, want %d", len(spec.Questions[4].AcceptedAnswers), MaxAnswerAliases)
	}

	// Sparse MCQ selecting absent option B must fail.
	_, err = ParseRows("s-sparse-bad", nil, [][]string{
		sparseHdr,
		{"mcq", "Sparse bad?", "OptA", "", "OptC", "B", "", "", "", "", "", "", ""},
	})
	if err == nil {
		t.Errorf("expected error when sparse MCQ references empty option_b")
	}
}

func TestSheetsHardenR248ImageURLObfuscatedHostRedirectsAndDial(t *testing.T) {
	// NormalizeImageURL additional paths.
	longFormula := fmt.Sprintf(`=IMAGE("https://cdn.example.com/%s.png")`, strings.Repeat("a", MaxURLLength+300))
	cases := []struct {
		in   string
		want string
	}{
		{`"https://cdn.example.com/quoted.png"`, "https://cdn.example.com/quoted.png"},
		{`=IMAGE("https://cdn.example.com/dquote.png", 1)`, "https://cdn.example.com/dquote.png"},
		{longFormula, longFormula},
		{"https://drive.google.com/file/u/1/d/1234567890abcdef/view?usp=sharing", "https://drive.google.com/thumbnail?id=1234567890abcdef&sz=w1600"},
		{"https://drive.google.com/open?id=1234567890abcdef", "https://drive.google.com/thumbnail?id=1234567890abcdef&sz=w1600"},
		{"https://drive.google.com/uc?id=1234567890abcdef&export=download", "https://drive.google.com/thumbnail?id=1234567890abcdef&sz=w1600"},
		{"https://drive.google.com/download?id=short", "https://drive.google.com/download?id=short"},
		{"https://drive.google.com/drive/folders/1234567890abcdef", "https://drive.google.com/drive/folders/1234567890abcdef"},
		{"https://dropbox.com/s/abcdef123/img.png?dl=1", "https://dropbox.com/s/abcdef123/img.png?raw=1"},
		{"https://dropbox.com/home/img.png", "https://dropbox.com/home/img.png"},
		{"/relative/no-host.png", "/relative/no-host.png"},
	}
	for _, tc := range cases {
		if got := NormalizeImageURL(tc.in); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// validateHTTPSURL with requireHTTPS=false vs true.
	if err := validateHTTPSURL("http://cdn.example.com/img.png", false); err != nil {
		t.Errorf("expected http allowed when requireHTTPS=false: %v", err)
	}
	if err := validateHTTPSURL("http://cdn.example.com/img.png", true); err == nil {
		t.Errorf("expected http rejected when requireHTTPS=true")
	}
	if err := validateHTTPSURL("ftp://cdn.example.com/img.png", false); err == nil {
		t.Errorf("expected ftp rejected")
	}

	// isObfuscatedNumericHost edge cases.
	for _, obf := range []string{"2130706433", "0x7f000001", "0177.0.0.1", "0x7f.1", "2130706433."} {
		if !isObfuscatedNumericHost(obf) {
			t.Errorf("isObfuscatedNumericHost(%q) = false, want true", obf)
		}
	}
	for _, ok := range []string{"", "1..2", "example.com", "1.example.com"} {
		if isObfuscatedNumericHost(ok) {
			t.Errorf("isObfuscatedNumericHost(%q) = true, want false", ok)
		}
	}

	// newSafeOAuthHTTPClient redirect policy.
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	okReq := httptest.NewRequest(http.MethodGet, "https://sheets.googleapis.com:443/v4/spreadsheets/abc", nil)
	if err := oauthClient.CheckRedirect(okReq, []*http.Request{okReq}); err != nil {
		t.Errorf("expected sheets.googleapis.com:443 redirect allowed, got %v", err)
	}
	for _, badURL := range []string{
		"http://sheets.googleapis.com/v4/x",
		"https://docs.google.com/v4/x",
		"https://sheets.googleapis.com:8443/v4/x",
	} {
		r := httptest.NewRequest(http.MethodGet, badURL, nil)
		if err := oauthClient.CheckRedirect(r, []*http.Request{okReq}); err == nil {
			t.Errorf("expected OAuth redirect to %q blocked", badURL)
		}
	}
	if err := oauthClient.CheckRedirect(okReq, make([]*http.Request, 5)); err == nil {
		t.Errorf("expected OAuth redirect #5 blocked")
	}

	// NewSafeHTTPClient preserves auth headers on same host & effective port (implicit vs explicit 443).
	pubClient := NewSafeHTTPClient(5 * time.Second)
	uStart, _ := url.Parse("https://cdn.example.com/start")
	startReq := httptest.NewRequest(http.MethodGet, uStart.String(), nil)
	sameReq := httptest.NewRequest(http.MethodGet, "https://cdn.example.com:443/next", nil)
	sameReq.Header.Set("Authorization", "Bearer dummy-r248")
	sameReq.Header.Set("Cookie", "sid=dummy")
	if err := pubClient.CheckRedirect(sameReq, []*http.Request{startReq}); err != nil {
		t.Fatalf("unexpected same-origin redirect error: %v", err)
	}
	if sameReq.Header.Get("Authorization") == "" || sameReq.Header.Get("Cookie") == "" {
		t.Errorf("expected auth headers preserved on same host and effective port")
	}

	// safeDialWithDeps: mixed safe+blocked DNS response fails closed before dialing safe IP;
	// fallback succeeds when first safe IP fails dial and second succeeds.
	calledDial := false
	_, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("1.1.1.1")},
				{IP: net.ParseIP("169.254.169.254")},
			}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			calledDial = true
			return nil, nil
		})
	if err == nil || calledDial {
		t.Errorf("expected fail-closed on mixed DNS without dialing, got err=%v calledDial=%v", err, calledDial)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	var attempts []string
	conn, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("1.1.1.1")},
				{IP: net.ParseIP("8.8.8.8")},
			}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			attempts = append(attempts, addr)
			if len(attempts) == 1 {
				return nil, errors.New("first unreachable")
			}
			return c1, nil
		})
	if err != nil || conn != c1 || len(attempts) != 2 || attempts[1] != "8.8.8.8:443" {
		t.Errorf("fallback dial = (conn=%v err=%v attempts=%v)", conn, err, attempts)
	}

	// Pre-canceled context returns before lookup.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	lookupCalled := false
	_, err = safeDialWithDeps(cctx, "tcp", "example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			lookupCalled = true
			return nil, nil
		},
		func(context.Context, string, string) (net.Conn, error) { return nil, nil })
	if !errors.Is(err, context.Canceled) || lookupCalled {
		t.Errorf("expected canceled error without lookup, got err=%v lookupCalled=%v", err, lookupCalled)
	}
}

func TestSheetsHardenR248PublicAndOAuthFlowEdgesAndDemo(t *testing.T) {
	sheetID := strings.Repeat("D", 24)
	sheetURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	// LoadFromURLWithBase happy path and tab error wrapping.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("sheet") {
		case "Meta":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("title,lang\nPublic R248,en\n"))
		case "Questions":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("question,option_a,option_b,correct_option\nQ?,A,B,A\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	spec, err := LoadFromURLWithBase(context.Background(), sheetURL, srv.URL)
	if err != nil || spec.Title != "Public R248" || len(spec.Questions) != 1 {
		t.Fatalf("LoadFromURLWithBase = (spec=%+v, err=%v)", spec, err)
	}

	// fetchTabCSVBytes with HTML content-type even when body looks like CSV, and doctype with text/plain.
	for _, tc := range []struct {
		name string
		ct   string
		body string
	}{
		{"html_ct_csv_body", "text/html; charset=utf-8", "title\nQuiz\n"},
		{"plain_ct_doctype", "text/plain", "  <!DOCTYPE HTML><html>signin</html>"},
	} {
		cl := &http.Client{
			Transport: r248RoundTripFunc(func(*http.Request) (*http.Response, error) {
				rec := httptest.NewRecorder()
				rec.Header().Set("Content-Type", tc.ct)
				_, _ = rec.WriteString(tc.body)
				return rec.Result(), nil
			}),
		}
		if _, err := fetchTabCSVBytes(nil, cl, "https://docs.example.com", sheetID, "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
			t.Errorf("%s: err = %v, want ErrPublicSheetAuthGate", tc.name, err)
		}
	}

	// resolveOAuthTabsAndFetch prefers singular "question" over firstNonMeta tab.
	var pickedRanges []string
	resolveClient := &http.Client{
		Transport: r248RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			if strings.Contains(r.URL.Path, "values:batchGet") {
				pickedRanges = append([]string(nil), r.URL.Query()["ranges"]...)
				_ = json.NewEncoder(rec).Encode(map[string]any{
					"valueRanges": []map[string]any{
						{"values": [][]any{{"question", "correct_answer"}, {"Q?", "42"}}},
					},
				})
			} else {
				_ = json.NewEncoder(rec).Encode(map[string]any{
					"properties": map[string]any{"title": "Singular Tab"},
					"sheets": []map[string]any{
						{"properties": map[string]any{"title": "Notes"}},
						{"properties": map[string]any{"title": "QUESTION"}},
					},
				})
			}
			return rec.Result(), nil
		}),
	}
	resSpec, err := resolveOAuthTabsAndFetch(context.Background(), resolveClient, "https://sheets.example.com", sheetID, "dummy-tok-r248")
	if err != nil {
		t.Fatalf("resolveOAuthTabsAndFetch singular failed: %v", err)
	}
	if len(pickedRanges) != 1 || pickedRanges[0] != "'QUESTION'" || resSpec.Title != "Singular Tab" {
		t.Errorf("unexpected singular tab resolution: ranges=%v title=%q", pickedRanges, resSpec.Title)
	}

	// Direct OAuth 200 invalid JSON & matrix bounds error.
	badJSONClient := &http.Client{
		Transport: r248RoundTripFunc(func(*http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.WriteHeader(http.StatusOK)
			_, _ = rec.WriteString("{invalid")
			return rec.Result(), nil
		}),
	}
	if _, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-tok-r248", "https://sheets.example.com", badJSONClient); err == nil || !strings.Contains(err.Error(), "decode") {
		t.Errorf("expected decode error, got %v", err)
	}

	// DemoQuiz and DemoQuizForLang fallback.
	en := DemoQuiz()
	fr := DemoQuizForLang("  FR ")
	fallback := DemoQuizForLang("de")
	if en.Lang != "en" || fr.Lang != "fr" || fallback.Lang != "en" || len(en.Questions) == 0 || len(fr.Questions) == 0 {
		t.Errorf("unexpected demo quizzes: en=%q fr=%q fallback=%q", en.Lang, fr.Lang, fallback.Lang)
	}
}

func TestSheetsHardenR248ConcurrentRace(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if _, err := ParseFlexibleFloat("-1.234,56"); err != nil {
					t.Errorf("g%d ParseFlexibleFloat: %v", id, err)
					return
				}
				_ = isObfuscatedNumericHost("0x7f000001")
				_ = NormalizeImageURL(`=IMAGE("https://cdn.example.com/pic.png", 1)`)
				_ = DemoQuizForLang("fr")
				rows := [][]string{
					{"question", "option_a", "option_b", "option_c", "correct_option", "tolerance"},
					{"Sparse?", "A", "", "C", "C", "-0.0"},
				}
				if _, err := ParseRows("s-race-r248", nil, rows); err != nil {
					t.Errorf("g%d ParseRows: %v", id, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}
