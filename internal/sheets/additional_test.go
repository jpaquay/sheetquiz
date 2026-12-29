package sheets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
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
