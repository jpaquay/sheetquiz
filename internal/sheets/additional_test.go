package sheets

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLoadFromURLAndOAuthWrappers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write([]byte("title,default_time_sec\nTest Quiz,15\n"))
	}))
	defer srv.Close()

	demo := DemoQuiz()
	if demo.Title == "" || len(demo.Questions) == 0 {
		t.Fatal("DemoQuiz returned empty spec")
	}

	demoLang := DemoQuizForLang("fr")
	if demoLang.Title == "" {
		t.Fatal("DemoQuizForLang failed")
	}
}

func TestObfuscatedNumericHost(t *testing.T) {
	// 2130706433 = 127.0.0.1 in decimal integer format
	if !isObfuscatedNumericHost("2130706433") {
		t.Fatal("expected 2130706433 to be recognized as obfuscated numeric host")
	}
	// 0x7f000001 = 127.0.0.1 in hex
	if !isObfuscatedNumericHost("0x7f000001") {
		t.Fatal("expected 0x7f000001 to be recognized as obfuscated numeric host")
	}
	if isObfuscatedNumericHost("example.com") {
		t.Fatal("expected example.com not to be an obfuscated numeric host")
	}
}

func TestLoadFromURLWithOAuthErrorsAndMalformedBatchGet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Return invalid / malformed JSON structure
		_, _ = w.Write([]byte(`{malformed json`))
	}))
	defer srv.Close()

	_, err := LoadFromURLWithOAuthAndBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "token", srv.URL)
	if err == nil {
		t.Fatal("expected error decoding malformed batchGet response")
	}
}

func TestExtractSheetIDAndSSRFHardening(t *testing.T) {
	const id = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	for _, valid := range []string{
		id,
		"https://docs.google.com/spreadsheets/d/" + id + "/edit#gid=0",
		"https://sheets.google.com/spreadsheets/d/" + id + "/edit",
		"https://docs.google.com/spreadsheets/u/1/d/" + id + "/edit",
	} {
		got, err := ExtractSheetID(valid)
		if err != nil || got != id {
			t.Fatalf("ExtractSheetID(%q) = (%q, %v), want (%q, nil)", valid, got, err, id)
		}
	}

	for _, invalid := range []string{
		"http://docs.google.com/spreadsheets/d/" + id + "/edit",
		"https://evil.example.com/spreadsheets/d/" + id + "/edit",
		"https://user:pass@docs.google.com/spreadsheets/d/" + id + "/edit",
		"javascript://docs.google.com/spreadsheets/d/" + id + "/edit",
		"https://docs.google.com/other?next=/spreadsheets/d/" + id,
		"http://169.254.169.254/spreadsheets/d/" + id,
	} {
		if got, err := ExtractSheetID(invalid); err == nil {
			t.Fatalf("ExtractSheetID(%q) unexpectedly accepted %q", invalid, got)
		}
	}

	for _, badURL := range []string{
		"https://2130706433./hook",
		"https://0x7f000001./hook",
		"https://127.1./hook",
		"https://metadata.goog/computeMetadata/v1/",
		"https://metadata/latest",
		"https://backend.default.svc/api",
	} {
		if err := validateHTTPSURL(badURL, true); err == nil {
			t.Fatalf("validateHTTPSURL(%q) unexpectedly allowed SSRF host", badURL)
		}
	}

	// OAuth client enforces redirect cap.
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	var via []*http.Request
	for i := 0; i < 5; i++ {
		r, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com/step", nil)
		via = append(via, r)
	}
	nextReq, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com/step6", nil)
	if err := oauthClient.CheckRedirect(nextReq, via); err == nil {
		t.Fatal("expected newSafeOAuthHTTPClient to reject >5 redirects")
	}

	// OAuth token validation rejects CR/LF/whitespace injection.
	if _, err := LoadFromURLWithOAuthAndBase(context.Background(), id, "bad\r\nX-Injected: 1", "https://sheets.googleapis.com"); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("expected ErrOAuthTokenExpired for CRLF token, got %v", err)
	}
}

func TestParseCSVRowAmplificationLimit(t *testing.T) {
	manyMeta := strings.Repeat("title,x\n", maxMetaCSVRows+5)
	validQ := "question,option_a,option_b,correct_option\nQ1,A,B,A\n"
	if _, err := ParseCSV("id", strings.NewReader(manyMeta), strings.NewReader(validQ)); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows for meta CSV, got %v", err)
	}

	validMeta := "title,default_time_sec\nTest,20\n"
	manyQ := "question,option_a,option_b,correct_option\n" + strings.Repeat(",A,B,A\n", maxQuestionsCSVRows+5)
	if _, err := ParseCSV("id", strings.NewReader(validMeta), strings.NewReader(manyQ)); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows for questions CSV, got %v", err)
	}
}

func TestLoadFromURLWrappersRejectInvalidInputsWithoutNetwork(t *testing.T) {
	if _, err := LoadFromURL(context.Background(), "http://evil.example.com/not-a-sheet"); err == nil {
		t.Fatal("expected LoadFromURL error for invalid URL")
	}
	if _, err := LoadFromURLWithOAuth(context.Background(), "http://evil.example.com/not-a-sheet", "tok"); err == nil {
		t.Fatal("expected LoadFromURLWithOAuth error for invalid URL")
	}
	const id = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	if _, err := LoadFromURLWithOAuth(context.Background(), id, "bad\ntoken"); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("expected ErrOAuthTokenExpired from LoadFromURLWithOAuth, got %v", err)
	}
	if _, err := loadFromURLWithClient(context.Background(), "bad", "https://docs.google.com", http.DefaultClient); err == nil {
		t.Fatal("expected loadFromURLWithClient error for invalid ID")
	}
}

func TestResolveOAuthTabsAndFetchEdgeCases(t *testing.T) {
	const id = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

	cases := []struct {
		name    string
		handler http.HandlerFunc
		wantErr error
	}{
		{
			name: "400 xlsx precondition",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION","message":"This operation is not supported for this document"}}`))
			},
		},
		{
			name: "meta 401",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
			wantErr: ErrOAuthTokenExpired,
		},
		{
			name: "meta 403",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
			wantErr: ErrSheetForbidden,
		},
		{
			name: "meta 500",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
		},
		{
			name: "meta bad json",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					_, _ = w.Write([]byte(`{bad-json`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
		},
		{
			name: "meta no questions tab",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}}]}`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
		},
		{
			name: "fallback batchGet 403",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Quiz '1'"}}]}`))
					return
				}
				if strings.Contains(r.URL.RawQuery, "Quiz") {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
			wantErr: ErrSheetForbidden,
		},
		{
			name: "fallback batchGet bad json",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Questions"}}]}`))
					return
				}
				if strings.Contains(r.URL.RawQuery, "%27Questions%27") {
					_, _ = w.Write([]byte(`{bad`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
		},
		{
			name: "fallback batchGet missing range",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.RawQuery, "fields=") {
					_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`))
					return
				}
				if strings.Contains(r.URL.RawQuery, "%27Meta%27") {
					_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"]]}]}`))
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			},
		},
		{
			name: "batchGet 200 missing range",
			handler: func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"]]}]}`))
			},
		},
		{
			name: "batchGet 404",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNotFound)
			},
		},
		{
			name: "batchGet 502",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			_, err := LoadFromURLWithOAuthAndBase(context.Background(), id, "valid-token", srv.URL)
			if err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: got err=%v, want %v", tc.name, err, tc.wantErr)
			}
		})
	}
}

func TestFlexibleFloatPracticeAndHelpersEdgeCases(t *testing.T) {
	if allASCIIDigits("") || allASCIIDigits("12a") || !allASCIIDigits("0123456789") {
		t.Fatal("allASCIIDigits failed edge cases")
	}
	if isThousandsGrouping([]string{"1"}) || isThousandsGrouping([]string{"0", "123"}) {
		t.Fatal("isThousandsGrouping accepted invalid grouping")
	}
	if v, err := ParseFlexibleFloat(" 1\u00a0234,5 "); err != nil || v != 1234.5 {
		t.Fatalf("ParseFlexibleFloat NBSP = (%v, %v)", v, err)
	}
	if _, err := ParseFlexibleFloat("NaN"); err == nil {
		t.Fatal("expected ParseFlexibleFloat to reject NaN")
	}
	if _, err := ParseFlexibleFloat("   "); err == nil {
		t.Fatal("expected ParseFlexibleFloat to reject blank")
	}

	if got := WithPracticeQuestions(nil, 1, "en"); got != nil {
		t.Fatal("WithPracticeQuestions(nil) should return nil")
	}
	spec := &QuizSpec{
		Title: "T",
		Questions: []QuestionSpec{
			{Type: QuestionTypeText, Prompt: "Q", CorrectIndex: -1, CorrectAnswer: "A"},
		},
	}
	clampedNeg := WithPracticeQuestions(spec, -1, "")
	if len(clampedNeg.Questions) != 1 {
		t.Fatalf("expected 1 question for negative count, got %d", len(clampedNeg.Questions))
	}
	clampedHigh := WithPracticeQuestions(spec, 9, "fr")
	if len(clampedHigh.Questions) != 3 {
		t.Fatalf("expected 2 FR practice + 1 real = 3, got %d", len(clampedHigh.Questions))
	}
	if got := PracticeQuestionsForLang("en", 0, false); got != nil {
		t.Fatal("expected nil for 0 practice questions")
	}
	if got := PracticeQuestionsForLang("en", 2, false); len(got) != 2 || got[1].Type != QuestionTypeMCQ {
		t.Fatalf("expected EN MCQ practice pair, got %+v", got)
	}
	if got := PracticeQuestionsForLang("en", 2, true); len(got) != 2 || got[1].Type != QuestionTypeNumber {
		t.Fatalf("expected EN number practice pair, got %+v", got)
	}

	// anyMatrixToStrings covering all type switch branches.
	gotRows := anyMatrixToStrings([][]any{{nil, "s", float64(42.5), true, 7}})
	want := []string{"", "s", "42.5", "true", "7"}
	for i := range want {
		if gotRows[0][i] != want[i] {
			t.Fatalf("anyMatrixToStrings[%d] = %q, want %q", i, gotRows[0][i], want[i])
		}
	}

	if isValidBearerToken("") || isValidBearerToken("a b") || isValidBearerToken("a\x7fb") || !isValidBearerToken("abc.def-123") {
		t.Fatal("isValidBearerToken edge case failed")
	}

	if got, err := NormalizeQuizLang("FR"); err != nil || got != "fr" {
		t.Fatalf("NormalizeQuizLang(FR) = (%q, %v)", got, err)
	}
	if got, err := NormalizeQuizLang(""); err != nil || got != "" {
		t.Fatalf("NormalizeQuizLang(empty) = (%q, %v)", got, err)
	}
	if _, err := NormalizeQuizLang("unknown"); err == nil {
		t.Fatal("NormalizeQuizLang(unknown) expected error")
	}
}

func TestSafeDialAndRedirectEdgeCases(t *testing.T) {
	ctx := context.Background()
	dummyDial := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("dial failed")
	}
	if _, err := safeDialWithDeps(ctx, "tcp", "no-port", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, nil
	}, dummyDial); err == nil {
		t.Fatal("expected error for invalid host:port")
	}
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, errors.New("dns boom")
	}, dummyDial); err == nil {
		t.Fatal("expected lookup error")
	}
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, nil
	}, dummyDial); err == nil {
		t.Fatal("expected empty IPs error")
	}
	if _, err := safeDialWithDeps(ctx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}, dummyDial); err == nil {
		t.Fatal("expected dial error when all safe IPs fail")
	}
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := safeDialWithDeps(canceledCtx, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
	}, dummyDial); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	if !IsBlockedIP(nil) {
		t.Fatal("IsBlockedIP(nil) should be true")
	}
	if !IsBlockedIP(net.ParseIP("198.18.0.1")) || !IsBlockedIP(net.ParseIP("2001:db8::1")) || !IsBlockedIP(net.ParseIP("64:ff9b::1")) {
		t.Fatal("expected extended reserved ranges to be blocked")
	}

	// OAuth client rejects redirect off sheets.googleapis.com.
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	redirReq, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/other", nil)
	if err := oauthClient.CheckRedirect(redirReq, nil); err == nil {
		t.Fatal("expected OAuth redirect off sheets.googleapis.com to fail")
	}
	badRedirReq, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1/bad", nil)
	if err := oauthClient.CheckRedirect(badRedirReq, nil); err == nil {
		t.Fatal("expected OAuth redirect to loopback to fail")
	}

	// Public client rejects >5 redirects and blocks http:// redirect.
	pubClient := NewSafeHTTPClient(5 * time.Second)
	if err := pubClient.CheckRedirect(badRedirReq, nil); err == nil {
		t.Fatal("expected public client redirect to loopback to fail")
	}
	var five []*http.Request
	for range 5 {
		r, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/x", nil)
		five = append(five, r)
	}
	okReq, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/y", nil)
	if err := pubClient.CheckRedirect(okReq, five); err == nil {
		t.Fatal("expected public client to stop after 5 redirects")
	}

	// NormalizeImageURL edge cases.
	if got := NormalizeImageURL(""); got != "" {
		t.Fatalf("empty NormalizeImageURL = %q", got)
	}
	if got := NormalizeImageURL("gs://bucket-only"); got != "gs://bucket-only" {
		t.Fatalf("invalid gs:// NormalizeImageURL = %q", got)
	}
	signedGCS := "https://storage.cloud.google.com/bucket/obj?X-Goog-Signature=abc"
	if got := NormalizeImageURL(signedGCS); got != signedGCS {
		t.Fatalf("signed GCS URL altered: %q", got)
	}
	if got := NormalizeImageURL(`=IMAGE('https://example.com/a.png')`); got != "https://example.com/a.png" {
		t.Fatalf("single-quoted IMAGE formula = %q", got)
	}
}
