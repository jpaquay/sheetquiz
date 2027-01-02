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

func TestSheetsHardenR269ReadBoundedSanitizeAndCSVLimits(t *testing.T) {
	t.Parallel()

	if _, err := readBounded(nil, 10); err == nil {
		t.Fatal("expected error for nil reader")
	}
	if _, err := readBounded(strings.NewReader("a"), -1); err == nil {
		t.Fatal("expected error for negative limit")
	}
	if _, err := readBounded(strings.NewReader("a"), math.MaxInt64); err == nil {
		t.Fatal("expected error for math.MaxInt64 limit")
	}
	got, err := readBounded(strings.NewReader("abcd"), 4)
	if err != nil || string(got) != "abcd" {
		t.Fatalf("expected exact-limit read success, got %q err=%v", string(got), err)
	}
	if _, err := readBounded(strings.NewReader("abcde"), 4); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge, got %v", err)
	}

	// Preserve ZWJ/ZWNJ and basic whitespace while stripping unsafe format/tag/bidi/invalid UTF-8.
	dirty := "Hi\u200dThere\u200c\tline\n\r\u00ad\u202e\u2066\u2069\ufff9\ufffa\ufffb\U000e0001\U000e0041\U000e007f" + string([]byte{0xff, 0xfe})
	cleaned := sanitizeSheetText(dirty)
	if !strings.Contains(cleaned, "Hi\u200dThere\u200c\tline") {
		t.Fatalf("sanitizeSheetText dropped ZWJ/ZWNJ or tab: %q", cleaned)
	}
	for _, r := range []rune{'\u00ad', '\u202e', '\u2066', '\u2069', '\ufff9', '\ufffa', '\ufffb', '\U000e0001', '\U000e0041', '\U000e007f'} {
		if strings.ContainsRune(cleaned, r) {
			t.Fatalf("sanitizeSheetText failed to strip rune %U", r)
		}
	}

	// truncateForErr must respect UTF-8 rune boundaries.
	if s := truncateForErr("café résumé", 4); s != "café…" {
		t.Fatalf("unexpected truncateForErr result: %q", s)
	}
	if s := truncateForErr("abc", 0); s != "abc" {
		t.Fatalf("truncateForErr with maxRunes<=0 should return input, got %q", s)
	}

	// readCSVRecords bounds: rows, columns, and row byte size.
	var rowBuf strings.Builder
	for i := 0; i < 4; i++ {
		rowBuf.WriteString("q\n")
	}
	if recs, err := readCSVRecords([]byte(rowBuf.String()), 4); err != nil || len(recs) != 4 {
		t.Fatalf("expected 4 rows allowed, got %d err=%v", len(recs), err)
	}
	if _, err := readCSVRecords([]byte(rowBuf.String()), 3); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows, got %v", err)
	}
	tooManyCols := strings.Repeat("a,", maxCSVColumns) + "z\n"
	if _, err := readCSVRecords([]byte(tooManyCols), 10); !errors.Is(err, ErrTooManyCSVColumns) {
		t.Fatalf("expected ErrTooManyCSVColumns, got %v", err)
	}
	tooLargeRow := strings.Repeat("x", maxCSVRowBytes+1) + "\n"
	if _, err := readCSVRecords([]byte(tooLargeRow), 10); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}
}

func TestSheetsHardenR269MCQCompactionHeaderDuplicatesAndOpenAliases(t *testing.T) {
	t.Parallel()

	// Sparse MCQ options: option_a empty, B and C populated -> B maps to compacted index 0, C to 1.
	metaRows := [][]string{
		{"title", "scoring_mode", "lang", "default_time_sec"},
		{"R269 Quiz", "vitesse", "fr_BE", "5"},
	}
	qRows := [][]string{
		{"question", "QUESTION", "option_a", "option_b", "option_c", "correct_option", "correct_answer", "tolerance"},
		{"First?", "IgnoredDup", "", "Beta", "Gamma", "B", "", ""},
		{"Second?", "IgnoredDup", "", "Beta", "Gamma", "C", "", ""},
		{"Num?", "IgnoredDup", "", "", "", "", "1,234.50|1234,5", "-0"},
	}
	spec, err := ParseRows("sheet-r269", metaRows, qRows)
	if err != nil {
		t.Fatalf("ParseRows: %v", err)
	}
	if spec.ScoringMode != "speed" || spec.Lang != "fr" || spec.DefaultTimeSec != 5 {
		t.Fatalf("unexpected meta normalization: %+v", spec)
	}
	if len(spec.Questions) != 3 {
		t.Fatalf("expected 3 questions, got %d", len(spec.Questions))
	}
	if spec.Questions[0].Prompt != "First?" || spec.Questions[0].CorrectIndex != 0 {
		t.Fatalf("unexpected q0: %+v", spec.Questions[0])
	}
	if spec.Questions[1].CorrectIndex != 1 {
		t.Fatalf("unexpected q1: %+v", spec.Questions[1])
	}
	if math.Signbit(spec.Questions[2].Tolerance) || spec.Questions[2].Tolerance != 0 {
		t.Fatalf("expected -0 tolerance normalized to +0, got %v", spec.Questions[2].Tolerance)
	}

	// Rejecting option A when option_a is empty.
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "option_a", "option_b", "option_c", "correct_option"},
		{"Bad?", "", "Beta", "Gamma", "A"},
	}); err == nil {
		t.Fatal("expected error for correct_option A when option_a is empty")
	}

	// Alias count and length boundaries, TODO rejection, empty pipe segments.
	okAliases := make([]string, MaxAnswerAliases)
	for i := range okAliases {
		okAliases[i] = fmt.Sprintf("ans%d", i)
	}
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Ok?", "text", strings.Join(okAliases, "||") + "|"},
	}); err != nil {
		t.Fatalf("expected %d aliases to succeed, got %v", MaxAnswerAliases, err)
	}
	tooManyAliases := append(append([]string{}, okAliases...), "extra")
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"TooMany?", "text", strings.Join(tooManyAliases, "|")},
	}); err == nil {
		t.Fatal("expected error exceeding MaxAnswerAliases")
	}
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Todo?", "text", "todo: fill in"},
	}); err == nil {
		t.Fatal("expected error for TODO answer")
	}
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Long?", "text", strings.Repeat("a", MaxAnswerRunes+1)},
	}); err == nil {
		t.Fatal("expected error exceeding MaxAnswerRunes")
	}
	if _, err := ParseRows("s", nil, [][]string{
		{"question", "type", "correct_answer", "tolerance"},
		{"NegTol?", "number", "10", "-0.1"},
	}); err == nil {
		t.Fatal("expected error for negative tolerance")
	}
	if _, err := ParseRows("s", [][]string{{"webhook_url"}, {"http://example.test/hook"}}, [][]string{
		{"question", "correct_answer"}, {"Q", "A"},
	}); err == nil {
		t.Fatal("expected error for non-HTTPS webhook_url")
	}
	if _, err := ParseRows("s", [][]string{{"default_time_sec"}, {"301"}}, [][]string{
		{"question", "correct_answer"}, {"Q", "A"},
	}); err == nil {
		t.Fatal("expected error for default_time_sec > 300")
	}
}

func TestSheetsHardenR269PracticeCloningDemoAndOAuthFetchEdges(t *testing.T) {
	t.Parallel()

	if WithPracticeQuestions(nil, 2, "en") != nil {
		t.Fatal("WithPracticeQuestions(nil) must return nil")
	}

	// MCQ-only spec gets T/F warm-up as 2nd question; original slice stays unmutated.
	orig := &QuizSpec{
		SheetID: "orig",
		Lang:    "fr",
		Questions: []QuestionSpec{
			{Index: 0, Type: QuestionTypeMCQ, Prompt: "Q0", Options: []string{"A", "B"}, CorrectIndex: 0, TimeSec: 15},
		},
	}
	clamped := WithPracticeQuestions(orig, 5, "")
	if len(clamped.Questions) != 3 || len(orig.Questions) != 1 {
		t.Fatalf("expected cloned=3 orig=1, got cloned=%d orig=%d", len(clamped.Questions), len(orig.Questions))
	}
	if clamped.Questions[1].Type != QuestionTypeMCQ || clamped.Questions[2].Index != 2 {
		t.Fatalf("unexpected warm-up layout: %+v", clamped.Questions)
	}
	noWarmup := WithPracticeQuestions(orig, -3, "en")
	if len(noWarmup.Questions) != 1 {
		t.Fatalf("negative count should clamp to 0, got %d", len(noWarmup.Questions))
	}

	// Demo quizzes never leak answer keys via JSON serialization.
	for _, d := range []*QuizSpec{DemoQuiz(), DemoQuizForLang("fr"), DemoQuizForLang("en")} {
		if len(d.Questions) == 0 {
			t.Fatalf("empty demo quiz for %q", d.SheetID)
		}
		b, err := json.Marshal(d.Questions)
		if err != nil {
			t.Fatalf("marshal demo questions: %v", err)
		}
		out := string(b)
		for _, forbidden := range []string{"correct_index", "accepted_answers", "correct_answer", "explanation"} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("demo JSON leaked %q: %s", forbidden, out)
			}
		}
	}

	// OAuth fetch edge cases: nil ctx/client + invalid token, 404, 401, 403, 500, <2 valueRanges, Meta-only fallback, duplicate Meta + singular question tab.
	const sheetID = "1ZyXwVuTsRqPoNmLkJiHgFeDcBa"
	const sheetURL = "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	if _, err := loadFromURLWithOAuthClient(nil, sheetURL, "bad token", "https://example.test", nil); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("expected ErrOAuthTokenExpired for invalid bearer token, got %v", err)
	}

	var mode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "401":
			w.WriteHeader(http.StatusUnauthorized)
		case "403":
			w.WriteHeader(http.StatusForbidden)
		case "404":
			w.WriteHeader(http.StatusNotFound)
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		case "short-ranges":
			_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"],["T"]]}]}`))
		case "meta-only":
			if strings.Contains(r.URL.RawQuery, "fields=") {
				_, _ = w.Write([]byte(`{"properties":{"title":"Only Meta"},"sheets":[{"properties":{"title":"Meta"}}]}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range: Questions"}}`))
		case "dup-meta-singular-q":
			if strings.Contains(r.URL.RawQuery, "fields=") {
				_, _ = w.Write([]byte(`{"properties":{"title":"Doc"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"meta"}},{"properties":{"title":"question"}}]}`))
				return
			}
			if strings.Contains(r.URL.RawQuery, "ranges=Meta&") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"message":"bad range"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"],["Singular Tab Quiz"]]},{"values":[["question","correct_answer"],["Q1","A1"]]}]}`))
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		mode string
		want error
	}{
		{"401", ErrOAuthTokenExpired},
		{"403", ErrSheetForbidden},
	} {
		mode = tc.mode
		if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "valid-tok", srv.URL); !errors.Is(err, tc.want) {
			t.Fatalf("mode %s: got %v, want %v", tc.mode, err, tc.want)
		}
	}
	for _, m := range []string{"404", "500", "short-ranges", "meta-only"} {
		mode = m
		if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "valid-tok", srv.URL); err == nil {
			t.Fatalf("mode %s: expected error", m)
		}
	}
	mode = "dup-meta-singular-q"
	resolved, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetURL, "valid-tok", srv.URL)
	if err != nil || resolved.Title != "Singular Tab Quiz" || len(resolved.Questions) != 1 {
		t.Fatalf("dup-meta-singular-q unexpected result: spec=%+v err=%v", resolved, err)
	}

	// fetchTabCSVBytes BOM + HTML auth gate and oversize rejection.
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("sheet") {
		case "BOM":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("\xef\xbb\xbf  \n\xef\xbb\xbf<!DOCTYPE html><html>Sign in</html>"))
		case "CT":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("not csv"))
		case "BIG":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write(bytes.Repeat([]byte("a"), MaxCSVBytes+1))
		}
	}))
	defer htmlSrv.Close()

	for _, tab := range []string{"BOM", "CT"} {
		if _, err := fetchTabCSVBytes(context.Background(), htmlSrv.Client(), htmlSrv.URL, sheetID, tab); !errors.Is(err, ErrPublicSheetAuthGate) {
			t.Fatalf("tab %s: expected ErrPublicSheetAuthGate, got %v", tab, err)
		}
	}
	if _, err := fetchTabCSVBytes(context.Background(), htmlSrv.Client(), htmlSrv.URL, sheetID, "BIG"); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("tab BIG: expected ErrCSVTooLarge, got %v", err)
	}
}

func TestSheetsHardenR269IPv6SSRFMatrixSafeDialRedirectsAndImageURLs(t *testing.T) {
	t.Parallel()

	blockedIPs := []string{
		"0.1.2.3", "192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1",
		"203.0.113.1", "240.0.0.1", "224.0.0.1", "fc00::1", "fec0::1",
		"64:ff9b::127.0.0.1", "64:ff9b:1::1", "::192.0.2.1", "::ffff:0:127.0.0.1",
		"::ffff:0:192.0.2.1", "100::1", "2001:db8::1", "2001:2::1",
		"2002:c000:0201::", "2001::1", "ff02::1",
	}
	if !IsBlockedIP(nil) {
		t.Fatal("nil IP must be blocked")
	}
	for _, raw := range blockedIPs {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("failed to parse test IP %q", raw)
		}
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%s) = false, want true", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "2606:4700:4700::1111", "::ffff:0:8.8.8.8"} {
		if IsBlockedIP(net.ParseIP(raw)) {
			t.Errorf("IsBlockedIP(%s) = true, want false", raw)
		}
	}

	// safeDialWithDeps: mixed public+blocked aborts without dialing; two public falls back; zone-id blocked; empty lookup fails.
	dialCalls := 0
	_, err := safeDialWithDeps(context.Background(), "tcp", "mix.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			dialCalls++
			return nil, errors.New("should not dial")
		},
	)
	if err == nil || dialCalls != 0 {
		t.Fatalf("expected block with 0 dial calls, got err=%v calls=%d", err, dialCalls)
	}

	var tried []string
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	conn, err := safeDialWithDeps(context.Background(), "tcp", "fb.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
		},
		func(_ context.Context, _, addr string) (net.Conn, error) {
			tried = append(tried, addr)
			if len(tried) == 1 {
				return nil, errors.New("first failed")
			}
			return c1, nil
		},
	)
	if err != nil || conn != c1 || len(tried) != 2 {
		t.Fatalf("expected fallback to 2nd IP, got conn=%v tried=%v err=%v", conn, tried, err)
	}
	if _, err := safeDialWithDeps(context.Background(), "tcp", "[fe80::1%eth0]:443", nil, nil); err == nil {
		t.Fatal("expected IPv6 zone-id host blocked")
	}
	if _, err := safeDialWithDeps(context.Background(), "tcp", "empty.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }, nil); err == nil {
		t.Fatal("expected empty resolution error")
	}

	// Redirect policies: same-host different-port strips sensitive headers; >5 redirects stopped; OAuth locked to sheets.googleapis.com:443.
	pubClient := NewSafeHTTPClient(5 * time.Second)
	origReq, _ := http.NewRequest(http.MethodGet, "https://cdn.example.test/a", nil)
	nextReq, _ := http.NewRequest(http.MethodGet, "https://cdn.example.test:8443/b", nil)
	nextReq.Header.Set("Authorization", "Bearer dummy")
	nextReq.Header.Set("Proxy-Authorization", "Basic dummy")
	nextReq.Header.Set("Cookie", "sid=1")
	if err := pubClient.CheckRedirect(nextReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("unexpected redirect error: %v", err)
	}
	if nextReq.Header.Get("Authorization") != "" || nextReq.Header.Get("Proxy-Authorization") != "" || nextReq.Header.Get("Cookie") != "" {
		t.Fatal("expected auth/cookie headers stripped on port change")
	}
	if err := pubClient.CheckRedirect(nextReq, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected redirect limit error at 5 hops")
	}
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	badOAuthPort, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com:8443/v4/x", nil)
	if err := oauthClient.CheckRedirect(badOAuthPort, []*http.Request{origReq}); err == nil {
		t.Fatal("expected OAuth redirect off port 443 blocked")
	}
	badOAuthHost, _ := http.NewRequest(http.MethodGet, "https://other.googleapis.com/v4/x", nil)
	if err := oauthClient.CheckRedirect(badOAuthHost, []*http.Request{origReq}); err == nil {
		t.Fatal("expected OAuth redirect off sheets.googleapis.com blocked")
	}

	// NormalizeImageURL matrix.
	imgCases := []struct {
		in   string
		want string
	}{
		{"GS://my-bucket/dir/img.png", "https://storage.googleapis.com/my-bucket/dir/img.png"},
		{"gs://my-bucket/", "gs://my-bucket/"},
		{"gs:///img.png", "gs:///img.png"},
		{"https://storage.cloud.google.com/b/img.png?Signature=sig123&authuser=0", "https://storage.cloud.google.com/b/img.png?Signature=sig123&authuser=0"},
		{"https://storage.cloud.google.com/b/img.png?authuser=1&alt=media", "https://storage.googleapis.com/b/img.png?alt=media"},
		{"https://www.dropbox.com/scl/fi/id123/pic.png?rlkey=rk1&dl=0", "https://www.dropbox.com/scl/fi/id123/pic.png?raw=1&rlkey=rk1"},
		{"https://drive.google.com/thumbnail?id=FILEID123456&sz=w640", "https://drive.google.com/thumbnail?id=FILEID123456&sz=w640"},
		{"https://drive.google.com/uc?id=FILEID123456&resourcekey=rk9", "https://drive.google.com/thumbnail?id=FILEID123456&resourcekey=rk9&sz=w1600"},
		{"https://user:pass@drive.google.com/file/d/FILEID123456/view", "https://user:pass@drive.google.com/file/d/FILEID123456/view"},
		{`"=IMAGE('https://drive.google.com/file/d/FILEID123456/view')"`, "https://drive.google.com/thumbnail?id=FILEID123456&sz=w1600"},
	}
	for _, tc := range imgCases {
		if got := NormalizeImageURL(tc.in); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if _, err := url.Parse(NormalizeImageURL(imgCases[0].in)); err != nil {
		t.Fatalf("normalized URL failed to parse: %v", err)
	}
}

func TestSheetsHardenR269ConcurrentParseNormalizeAndSafeDialRace(t *testing.T) {
	t.Parallel()

	meta := "title,default_time_sec,scoring_mode,lang\nRace Quiz R269,15,speed,en\n"
	qs := "question,type,option_a,option_b,correct_option,correct_answer,tolerance\n" +
		"Q1,mcq,Alpha,Beta,A,,\n" +
		"Q2,number,,,,\"1,250.5\",0.5\n"

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				spec, err := ParseCSV("race-r269", strings.NewReader(meta), strings.NewReader(qs))
				if err != nil || len(spec.Questions) != 2 {
					t.Errorf("ParseCSV failed: spec=%v err=%v", spec, err)
					return
				}
				_ = WithPracticeQuestions(spec, 2, "fr")
				if v, err := ParseFlexibleFloat("1.234,56"); err != nil || v != 1234.56 {
					t.Errorf("ParseFlexibleFloat failed: v=%v err=%v", v, err)
				}
				_ = NormalizeImageURL("gs://bucket/a/b.png")
				_ = IsBlockedIP(net.ParseIP("64:ff9b::127.0.0.1"))
				_, _ = safeDialWithDeps(context.Background(), "tcp", "blocked.example.test:443",
					func(context.Context, string) ([]net.IPAddr, error) {
						return []net.IPAddr{{IP: net.ParseIP("2001:db8::1")}}, nil
					},
					func(context.Context, string, string) (net.Conn, error) {
						return nil, errors.New("should not dial")
					},
				)
			}
		}()
	}
	wg.Wait()
}
