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

func TestSheetsEdgesR11AdvancedParsingSanitizationAndRace(t *testing.T) {
	t.Run("concurrent_sheet_helpers_and_parsing", func(t *testing.T) {
		var wg sync.WaitGroup
		errCh := make(chan error, 32)

		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for j := 0; j < 50; j++ {
					// Test ExtractSheetID edge cases
					id, err := ExtractSheetID("1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms")
					if err != nil || id != "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms" {
						errCh <- errors.New("ExtractSheetID raw failed")
						return
					}

					// Test NormalizeImageURL
					img := NormalizeImageURL("=image(\"https://example.com/photo.jpg\")")
					if img != "https://example.com/photo.jpg" {
						errCh <- errors.New("NormalizeImageURL failed")
						return
					}

					// Test ParseFlexibleFloat
					val, err := ParseFlexibleFloat("  1,234.56  ")
					if err != nil || val != 1234.56 {
						errCh <- errors.New("ParseFlexibleFloat failed")
						return
					}

					// Test NormalizeQuizLang
					lang, err := NormalizeQuizLang("en")
					if err != nil || lang != "en" {
						errCh <- errors.New("NormalizeQuizLang failed")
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

	t.Run("offline_http_loader_errors", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("Not Found"))
		}))
		defer ts.Close()

		_, err := LoadFromURLWithBase(ctx, "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", ts.URL)
		if err == nil {
			t.Fatal("expected error when fetching from server returning 404")
		}
	})
}
