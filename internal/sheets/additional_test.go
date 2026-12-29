package sheets

import (
	"context"
	"errors"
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
