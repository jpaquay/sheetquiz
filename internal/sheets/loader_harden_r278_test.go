package sheets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r278RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r278RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func r278HTTPResp(status int, contentType, body string) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestSheetsHardenR278ResolveMCQCorrectIndexAndParseRowsAliases(t *testing.T) {
	// Sparse MCQ options: A populated, B blank, C populated, D populated.
	sparse := []indexedOpt{
		{letter: 'A', text: "Red"},
		{letter: 'C', text: "Blue"},
		{letter: 'D', text: "Green"},
	}
	for _, tc := range []struct {
		raw  string
		want int
	}{
		{"C", 1},
		{"B", -1},
		{"2", 1},
		{"4", -1},
		{"Option Blue", 1},
		{"Choix c:", 1},
		{"Choice D.", 2},
		{"green", 2},
		{"", -1},
		{"Z", -1},
	} {
		if got := resolveMCQCorrectIndex(tc.raw, sparse); got != tc.want {
			t.Errorf("resolveMCQCorrectIndex(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}

	// Meta scoring_mode "vitesse", language fallback, and default_time_sec exact boundaries.
	qRows := [][]string{
		{"type", "question", "option_a", "option_b", "correct_option", "correct_answer", "tolerance", "dry_run"},
		{"qcm", "Q1?", "Yes", "No", "A", "", "", "oui"},
		{"tf", "Q2?", "True", "False", "2", "", "", "vrai"},
		{"texte", "Q3?", "", "", "", " | Alpha | | Beta | ", "", "waar"},
		{"nombre", "Q4?", "", "", "", "3,14", "-0.0", "faux"},
		{"", "Auto text?", "", "", "", "ok", "", "nee"},
		{"", "Auto mcq?", "One", "Two", "Option 2)", "", "", "ja"},
	}
	spec, err := ParseRows("sheet-r278", [][]string{
		{"title", "scoring_mode", "language", "default_time_sec"},
		{"R278 Quiz", "vitesse", "fr-FR", "5"},
	}, qRows)
	if err != nil {
		t.Fatalf("ParseRows valid aliases: %v", err)
	}
	if spec.ScoringMode != "speed" || spec.Lang != "fr" || spec.DefaultTimeSec != 5 {
		t.Fatalf("unexpected meta: %+v", spec)
	}
	if len(spec.Questions) != 6 {
		t.Fatalf("got %d questions, want 6", len(spec.Questions))
	}
	if !spec.Questions[0].Practice || !spec.Questions[1].Practice || !spec.Questions[2].Practice || !spec.Questions[5].Practice {
		t.Fatalf("expected practice aliases true for Q0..Q2 and Q5")
	}
	if spec.Questions[3].Practice || spec.Questions[4].Practice {
		t.Fatalf("expected practice aliases false for Q3 and Q4")
	}
	for _, col := range []string{"warmup", "essai"} {
		s, err := ParseRows("sheet-r278", nil, [][]string{
			{"question", "option_a", "option_b", "correct_option", col},
			{"Warm?", "A", "B", "A", "true"},
		})
		if err != nil || !s.Questions[0].Practice {
			t.Errorf("expected header alias %q=true parsed as practice, got err=%v", col, err)
		}
	}
	if len(spec.Questions[2].AcceptedAnswers) != 2 || spec.Questions[2].AcceptedAnswers[0] != "Alpha" || spec.Questions[2].AcceptedAnswers[1] != "Beta" {
		t.Fatalf("unexpected text aliases: %v", spec.Questions[2].AcceptedAnswers)
	}
	if spec.Questions[3].Type != QuestionTypeNumber || spec.Questions[3].Tolerance != 0 || math.Signbit(spec.Questions[3].Tolerance) {
		t.Fatalf("expected normalized +0.0 tolerance, got %v", spec.Questions[3].Tolerance)
	}
	if spec.Questions[4].Type != QuestionTypeText || spec.Questions[5].Type != QuestionTypeMCQ || spec.Questions[5].CorrectIndex != 1 {
		t.Fatalf("unexpected auto-detected types: q4=%+v q5=%+v", spec.Questions[4], spec.Questions[5])
	}

	// default_time_sec boundary rejections and 300 acceptance.
	if _, err := ParseRows("sheet-r278", [][]string{{"default_time_sec"}, {"300"}}, qRows[:2]); err != nil {
		t.Fatalf("expected default_time_sec=300 accepted, got %v", err)
	}
	for _, bad := range []string{"4", "301"} {
		if _, err := ParseRows("sheet-r278", [][]string{{"default_time_sec"}, {bad}}, qRows[:2]); err == nil {
			t.Errorf("expected default_time_sec=%s rejected", bad)
		}
	}

	// Open-ended TODO guard and max alias boundary (20 ok, 21 rejected).
	if _, err := ParseRows("sheet-r278", nil, [][]string{
		{"type", "question", "correct_answer"},
		{"open", "Pending?", "todo: fill answer"},
	}); err == nil {
		t.Fatal("expected TODO answer rejected")
	}
	aliases20 := make([]string, MaxAnswerAliases)
	for i := range aliases20 {
		aliases20[i] = fmt.Sprintf("a%d", i)
	}
	if _, err := ParseRows("sheet-r278", nil, [][]string{
		{"type", "question", "correct_answer"},
		{"short_text", "Many?", strings.Join(aliases20, "|")},
	}); err != nil {
		t.Fatalf("expected %d aliases accepted, got %v", MaxAnswerAliases, err)
	}
	aliases21 := append(aliases20, "extra")
	if _, err := ParseRows("sheet-r278", nil, [][]string{
		{"type", "question", "correct_answer"},
		{"short_text", "TooMany?", strings.Join(aliases21, "|")},
	}); err == nil {
		t.Fatalf("expected %d aliases rejected", MaxAnswerAliases+1)
	}
}

func TestSheetsHardenR278NormalizeImageURLAndSSRFBounds(t *testing.T) {
	signedGCS := "https://storage.googleapis.com/my-bucket/pic.png?X-Goog-Signature=deadbeef&authuser=2"
	signedConsole := "https://storage.cloud.google.com/my-bucket/pic.png?Signature=abc&authuser=2"
	cases := []struct {
		in   string
		want string
	}{
		{"GS://my-bucket/dir/img.png", "https://storage.googleapis.com/my-bucket/dir/img.png"},
		{"gs://my-bucket/", "gs://my-bucket/"},
		{"gs:///only-obj", "gs:///only-obj"},
		{signedGCS, signedGCS},
		{signedConsole, signedConsole},
		{"https://storage.cloud.google.com/my-bucket/pic.png?authuser=1&v=2", "https://storage.googleapis.com/my-bucket/pic.png?v=2"},
		{"=IMAGE('https://drive.google.com/file/u/1/d/1234567890ab/view?usp=sharing&resourcekey=rk1', 2)", "https://drive.google.com/thumbnail?id=1234567890ab&resourcekey=rk1&sz=w1600"},
		{"https://drive.usercontent.google.com/download?id=1234567890ab", "https://drive.google.com/thumbnail?id=1234567890ab&sz=w1600"},
		{"https://drive.google.com/thumbnail?id=1234567890ab&sz=w800", "https://drive.google.com/thumbnail?id=1234567890ab&sz=w800"},
		{"https://drive.google.com/open?id=short", "https://drive.google.com/open?id=short"},
		{"https://www.dropbox.com/scl/fi/abc123/pic.png?rlkey=rk&dl=0", "https://www.dropbox.com/scl/fi/abc123/pic.png?raw=1&rlkey=rk"},
		{"<https://example.com/pic.png>", "https://example.com/pic.png"},
	}
	for _, tc := range cases {
		if got := NormalizeImageURL(tc.in); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// IPv4-mapped public allowed; SIIT loopback blocked; SIIT public allowed.
	if IsBlockedIP(net.ParseIP("::ffff:8.8.8.8")) {
		t.Fatal("expected IPv4-mapped public IP allowed")
	}
	if !IsBlockedIP(net.ParseIP("::ffff:0:127.0.0.1")) {
		t.Fatal("expected SIIT loopback IP blocked")
	}
	if IsBlockedIP(net.ParseIP("::ffff:0:8.8.8.8")) {
		t.Fatal("expected SIIT public IP allowed")
	}

	// safeDialWithDeps refuses mixed [public, blocked] DNS resolution without dialing.
	dialCalled := false
	_, err := safeDialWithDeps(context.Background(), "tcp", "mixed.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			dialCalled = true
			return nil, nil
		})
	if err == nil || dialCalled {
		t.Fatalf("expected mixed DNS rejected without dial, err=%v dialCalled=%v", err, dialCalled)
	}

	// safeDialWithDeps falls back from failed public IP to second public IP, then respects canceled ctx.
	attempts := 0
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	gotConn, err := safeDialWithDeps(context.Background(), "tcp", "multi.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("8.8.8.8")}}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			attempts++
			if attempts == 1 {
				return nil, errors.New("connect refused")
			}
			return c1, nil
		})
	if err != nil || gotConn == nil || attempts != 2 {
		t.Fatalf("expected fallback dial success on 2nd IP, err=%v attempts=%d", err, attempts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	_, err = safeDialWithDeps(ctx, "tcp", "cancel.example.test:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}, {IP: net.ParseIP("8.8.8.8")}}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			cancel()
			return nil, errors.New("first failed")
		})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled after mid-fallback cancel, got %v", err)
	}
}

func TestSheetsHardenR278OAuthFallbackReadBoundedAndHTMLAuthGate(t *testing.T) {
	sheetID := "1234567890abcdefghij"

	// 400 non-native Drive file returns immediately without metadata fallback.
	var calls int
	nonNativeClient := &http.Client{Transport: r278RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return r278HTTPResp(http.StatusBadRequest, "application/json", `{"error":{"status":"FAILED_PRECONDITION"}}`), nil
	})}
	_, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "oauth-tok-r278", "https://sheets.invalid", nonNativeClient)
	if err == nil || !strings.Contains(err.Error(), "not a native Google Sheet") || calls != 1 {
		t.Fatalf("expected single-call non-native error, calls=%d err=%v", calls, err)
	}

	// Fallback tab resolution: whitespace tab skipped, singular QUESTION matched, single quotes escaped.
	var seenBatchQuery string
	fallbackClient := &http.Client{Transport: r278RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "values:batchGet") && !strings.Contains(r.URL.RawQuery, "Sheet") {
			if strings.Contains(r.URL.RawQuery, "ranges=Meta&") {
				return r278HTTPResp(http.StatusBadRequest, "application/json", `{"error":{"message":"Unable to parse range"}}`), nil
			}
		}
		if strings.Contains(r.URL.RawQuery, "fields=properties.title") {
			return r278HTTPResp(http.StatusOK, "application/json", `{"properties":{"title":"Quiz's Title"},"sheets":[{"properties":{"title":"  "}},{"properties":{"title":"Sheet's 1"}}]}`), nil
		}
		seenBatchQuery = r.URL.RawQuery
		return r278HTTPResp(http.StatusOK, "application/json", `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q?","A","B","A"]]}]}`), nil
	})}
	spec, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "oauth-tok-r278", "https://sheets.invalid", fallbackClient)
	if err != nil {
		t.Fatalf("fallback OAuth load failed: %v", err)
	}
	if spec.Title != "Quiz's Title" || !strings.Contains(seenBatchQuery, "Sheet%27%27s") {
		t.Fatalf("expected title fallback & escaped quote in query, title=%q query=%q", spec.Title, seenBatchQuery)
	}

	// Meta-only spreadsheet returns error.
	metaOnlyClient := &http.Client{Transport: r278RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.RawQuery, "fields=properties.title") {
			return r278HTTPResp(http.StatusOK, "application/json", `{"sheets":[{"properties":{"title":"Meta"}}]}`), nil
		}
		return r278HTTPResp(http.StatusBadRequest, "application/json", `{}`), nil
	})}
	if _, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "oauth-tok-r278", "https://sheets.invalid", metaOnlyClient); err == nil {
		t.Fatal("expected error for Meta-only spreadsheet")
	}

	// readBounded edge cases.
	if _, err := readBounded(nil, 10); err == nil {
		t.Error("expected error for nil reader")
	}
	if _, err := readBounded(strings.NewReader("x"), -1); err == nil {
		t.Error("expected error for negative limit")
	}
	if _, err := readBounded(strings.NewReader("x"), math.MaxInt64); err == nil {
		t.Error("expected error for math.MaxInt64 limit")
	}
	if got, err := readBounded(strings.NewReader("abcd"), 4); err != nil || string(got) != "abcd" {
		t.Errorf("expected exact limit read success, got %q err=%v", got, err)
	}
	if _, err := readBounded(strings.NewReader("abcde"), 4); !errors.Is(err, ErrCSVTooLarge) {
		t.Errorf("expected ErrCSVTooLarge at limit+1, got %v", err)
	}

	// fetchTabCSVBytes HTML auth gate with repeated BOMs and text/html Content-Type.
	bomClient := &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278HTTPResp(http.StatusOK, "text/csv", "\xef\xbb\xbf \xef\xbb\xbf  <!DOCTYPE html><html>signin</html>"), nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), bomClient, "https://docs.invalid", sheetID, "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("expected ErrPublicSheetAuthGate for BOM HTML, got %v", err)
	}
	htmlCTClient := &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278HTTPResp(http.StatusOK, "text/html; charset=utf-8", "a,b\n1,2"), nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), htmlCTClient, "https://docs.invalid", sheetID, "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("expected ErrPublicSheetAuthGate for text/html CT, got %v", err)
	}

	// sanitizeSheetText: invalid raw byte stripped, valid 3-byte U+FFFD preserved, ZWSP stripped.
	cleaned := sanitizeSheetText("A\xffB\xef\xbf\xbdC\u200bD\u200dE")
	if cleaned != "AB\uFFFDCD\u200dE" {
		t.Fatalf("unexpected sanitizeSheetText result: %q", cleaned)
	}

	// WithPracticeQuestions clamping and lang fallback.
	if WithPracticeQuestions(nil, 2, "fr") != nil {
		t.Fatal("expected nil spec preserved")
	}
	base := &QuizSpec{SheetID: "s", Lang: "fr", Questions: []QuestionSpec{{Index: 7, Type: QuestionTypeMCQ, Prompt: "P", Options: []string{"A", "B"}}}}
	cloned0 := WithPracticeQuestions(base, -5, "")
	if len(cloned0.Questions) != 1 || cloned0.Questions[0].Index != 0 {
		t.Fatalf("expected count clamped to 0 and reindexed, got %+v", cloned0.Questions)
	}
	cloned2 := WithPracticeQuestions(base, 9, "")
	if len(cloned2.Questions) != 3 || !cloned2.Questions[0].Practice || !cloned2.Questions[1].Practice || cloned2.Questions[2].Index != 2 {
		t.Fatalf("expected count clamped to 2 with reindexing, got %+v", cloned2.Questions)
	}
	if !strings.Contains(cloned2.Questions[0].Prompt, "Échauffement") {
		t.Fatalf("expected spec.Lang 'fr' used, got %q", cloned2.Questions[0].Prompt)
	}
}

func TestSheetsHardenR278ConcurrentParseNormalizeAndOAuthRace(t *testing.T) {
	sheetID := "1234567890abcdefghij"
	metaCSV := "title,scoring_mode,lang\nConcurrent Quiz,vitesse,en\n"
	qCSV := "type,question,option_a,option_b,correct_option,correct_answer\nqcm,Q1?,A,B,A,\nnumber,Q2?,,,,1.234,56\n"
	oauthClient := &http.Client{Transport: r278RoundTripFunc(func(*http.Request) (*http.Response, error) {
		return r278HTTPResp(http.StatusOK, "application/json", `{"valueRanges":[{"range":"Meta","values":[["title"],["R278"]]},{"range":"Questions","values":[["question","option_a","option_b","correct_option"],["Q?","A","B","B"]]}]}`), nil
	})}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				if _, err := ParseCSV(sheetID, bytes.NewBufferString(metaCSV), bytes.NewBufferString(qCSV)); err != nil {
					t.Errorf("ParseCSV failed: %v", err)
				}
				if v, err := ParseFlexibleFloat("1.234,56"); err != nil || v != 1234.56 {
					t.Errorf("ParseFlexibleFloat failed: v=%v err=%v", v, err)
				}
				if got := NormalizeImageURL("gs://bucket/p.png"); got != "https://storage.googleapis.com/bucket/p.png" {
					t.Errorf("NormalizeImageURL failed: %q", got)
				}
				if _, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"); err != nil {
					t.Errorf("ExtractSheetID failed: %v", err)
				}
				if !IsBlockedIP(net.ParseIP("::ffff:0:127.0.0.1")) || IsBlockedIP(net.ParseIP("::ffff:8.8.8.8")) {
					t.Errorf("IsBlockedIP invariant failed")
				}
				if (id+i)%4 == 0 {
					if _, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "oauth-tok-r278", "https://sheets.invalid", oauthClient); err != nil {
						t.Errorf("OAuth load failed: %v", err)
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
