package sheets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSheetsEdgesR15AdvancedLoaderAndSanitizeRace(t *testing.T) {
	t.Run("loader_and_sanitize_concurrent_edge_cases", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 32)

		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for j := 0; j < 30; j++ {
					// Test ExtractSheetID edge cases
					sid, err := ExtractSheetID("https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit")
					if err != nil || sid != "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms" {
						errCh <- errors.New("ExtractSheetID URL failed")
						return
					}

					// Test NormalizeQuizLang
					lang, err := NormalizeQuizLang("FRENCH")
					if err != nil || lang != "fr" {
						errCh <- errors.New("NormalizeQuizLang failed")
						return
					}

					// Test ParseFlexibleFloat
					_, _ = ParseFlexibleFloat("42.5%")
				}
			}(i)
		}
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatal(err)
		}
	})

	t.Run("offline_loader_http_error_handling", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("Internal Server Error"))
		}))
		defer ts.Close()

		_, err := LoadFromURLWithBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", ts.URL)
		if err == nil {
			t.Fatal("expected error when loading from server returning 500")
		}
	})
}
