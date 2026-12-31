package sheets

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestR5SheetsIPAndNormalizationEdges(t *testing.T) {
	t.Run("is_blocked_ip_edges", func(t *testing.T) {
		blockedIPs := []string{
			"127.0.0.1",
			"10.0.0.1",
			"192.168.1.1",
			"172.16.0.1",
			"::1",
			"fe80::1",
		}
		for _, raw := range blockedIPs {
			ip := net.ParseIP(raw)
			if ip != nil && !IsBlockedIP(ip) {
				t.Errorf("expected IP %s to be blocked", raw)
			}
		}

		publicIP := net.ParseIP("8.8.8.8")
		if publicIP != nil && IsBlockedIP(publicIP) {
			t.Error("expected public IP 8.8.8.8 not to be blocked")
		}
	})

	t.Run("normalize_quiz_lang_edges", func(t *testing.T) {
		lang, err := NormalizeQuizLang(" EN ")
		if err != nil || lang != "en" {
			t.Errorf("expected 'en', got %q, err=%v", lang, err)
		}

		_, err = NormalizeQuizLang("invalid_lang_code_too_long")
		if err == nil {
			t.Error("expected error for overly long language code")
		}

		emptyLang, err := NormalizeQuizLang("")
		if err != nil || emptyLang != "" {
			t.Errorf("expected empty for empty lang, got %q, err=%v", emptyLang, err)
		}
	})

	t.Run("normalize_image_url_edges", func(t *testing.T) {
		safe := NormalizeImageURL("https://example.com/img.png")
		if safe != "https://example.com/img.png" {
			t.Errorf("got %q", safe)
		}

		formulaImg := NormalizeImageURL(`=IMAGE("https://example.com/img.png")`)
		if formulaImg != "https://example.com/img.png" {
			t.Errorf("expected unwrapped image URL, got %q", formulaImg)
		}
	})

	t.Run("parse_flexible_float_edges", func(t *testing.T) {
		f, err := ParseFlexibleFloat("  1,234.56  ")
		if err != nil || f != 1234.56 {
			t.Errorf("got %f, err=%v", f, err)
		}

		_, err = ParseFlexibleFloat("not-a-number")
		if err == nil {
			t.Error("expected error parsing invalid float")
		}
	})
}

func TestR5SheetsConcurrencyRace(t *testing.T) {
	var wg sync.WaitGroup
	errCh := make(chan error, 16)

	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for j := 0; j < 30; j++ {
				spec, err := ParseCSV("sheet-r5", strings.NewReader("title,default_time_sec\nQuiz\n"), strings.NewReader("question,option_a,option_b,correct_option\nQ,A,B,A\n"))
				if err != nil || spec == nil {
					errCh <- errors.New("ParseCSV failed under concurrency")
					return
				}

				demo := DemoQuizForLang("en")
				if demo == nil {
					errCh <- errors.New("DemoQuizForLang failed")
					return
				}

				_, _ = ExtractSheetID("1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms")
				_ = NormalizeImageURL("https://example.com/test.png")
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestR5SheetsLoadFromURLOAuthErrorHandling(t *testing.T) {
	ctx := context.Background()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error": {"code": 401, "message": "Token expired"}}`))
	}))
	defer ts.Close()

	_, err := LoadFromURLWithOAuthAndBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "expired-token", ts.URL)
	if err == nil {
		t.Fatal("expected error for unauthorized/expired token load, got nil")
	}
}
