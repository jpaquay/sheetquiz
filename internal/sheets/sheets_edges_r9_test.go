package sheets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestR9SheetsAdvancedEdgesAndRace(t *testing.T) {
	t.Run("concurrent_parse_and_sanitize", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 32)
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					csvMeta := "title,default_time_sec\nR9 Quiz\n15\n"
					csvData := "question,option_a,option_b,correct_option\nSample Q,A,B,A\n"
					spec, err := ParseCSV(
						"sheet-r9",
						strings.NewReader(csvMeta),
						strings.NewReader(csvData),
					)
					if err != nil || spec == nil {
						errCh <- errors.New("ParseCSV failed")
						return
					}

					f, err := ParseFlexibleFloat("  -1,234.56  ")
					if err != nil || f != -1234.56 {
						errCh <- errors.New("ParseFlexibleFloat failed")
						return
					}

					img := NormalizeImageURL("=IMAGE(\"https://example.com/test.png\")")
					if img != "https://example.com/test.png" {
						errCh <- errors.New("NormalizeImageURL failed")
						return
					}

					sid, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit")
					if err != nil || sid != "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms" {
						errCh <- errors.New("ExtractSheetID failed")
						return
					}
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})

	t.Run("offline_oauth_error_and_headers_edges", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"Forbidden"}}`))
		}))
		defer ts.Close()

		_, err := LoadFromURLWithOAuthAndBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "invalid-token", ts.URL)
		if err == nil {
			t.Fatal("expected error for 403 response")
		}
	})
}
