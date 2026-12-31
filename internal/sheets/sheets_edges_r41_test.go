package sheets

import (
	"sync"
	"testing"
	"time"
)

func TestSheetsEdgesR41TruncateAndFlexibleFloat(t *testing.T) {
	t.Run("truncate_for_err_edges", func(t *testing.T) {
		if s := truncateForErr("", 10); s != "" {
			t.Errorf("expected empty, got %q", s)
		}
		if s := truncateForErr("hello", 0); s != "hello" {
			t.Errorf("expected %q, got %q", "hello", s)
		}
		if s := truncateForErr("hello", 10); s != "hello" {
			t.Errorf("expected %q, got %q", "hello", s)
		}
		if s := truncateForErr("こんにちは", 2); s != "こん…" {
			t.Errorf("expected こん…, got %q", s)
		}
	})

	t.Run("parse_flexible_float_edges", func(t *testing.T) {
		// European format
		val, err := ParseFlexibleFloat("1.234,56")
		if err != nil || val != 1234.56 {
			t.Errorf("ParseFlexibleFloat EU failed: val=%v err=%v", val, err)
		}

		// Invalid thousands grouping
		_, err = ParseFlexibleFloat("12,345,67")
		if err == nil {
			t.Error("expected error for invalid thousands grouping")
		}

		// Underscore reject
		_, err = ParseFlexibleFloat("1_000")
		if err == nil {
			t.Error("expected error for underscore float")
		}
	})

	t.Run("oauth_client_and_redirects", func(t *testing.T) {
		client := newSafeOAuthHTTPClient(5 * time.Second)
		if client == nil || client.Timeout != 5*time.Second {
			t.Error("newSafeOAuthHTTPClient failed")
		}
	})

	t.Run("concurrent_sheets_edge_race", func(t *testing.T) {
		var wg sync.WaitGroup
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = ParseFlexibleFloat("1,234.56")
				_ = truncateForErr("test string truncation edge case", 5)
			}()
		}
		wg.Wait()
	})
}
