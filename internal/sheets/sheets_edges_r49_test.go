package sheets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestResolveOAuthTabsAndFetchMetaAndQuestionsBoundsR49(t *testing.T) {
	const sheetID = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"

	t.Run("metaTab present and Questions tab exceeds maxQuestionsCSVRows", func(t *testing.T) {
		var b strings.Builder
		b.WriteString(`{"valueRanges":[{"values":[["title"],["R49 Quiz"]]},{"values":[["question","option_a","option_b","correct_option"]`)
		for i := 0; i < maxQuestionsCSVRows; i++ {
			b.WriteString(`,["Q","A","B","A"]`)
		}
		b.WriteString(`]}]}`)
		payload := b.String()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if r.URL.Query().Get("ranges") == "Meta" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(payload))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`))
		}))
		defer srv.Close()

		_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-r49", srv.URL)
		if !errors.Is(err, ErrTooManyCSVRows) {
			t.Fatalf("expected ErrTooManyCSVRows, got %v", err)
		}
		if !strings.Contains(err.Error(), "parse Questions CSV") {
			t.Fatalf("expected wrapped Questions CSV context, got %v", err)
		}
	})

	t.Run("metaTab present and Meta row exceeds maxCSVRowBytes under race", func(t *testing.T) {
		oversized := strings.Repeat("x", maxCSVRowBytes+1)
		payload := `{"valueRanges":[{"values":[["title"],["` + oversized + `"]]},{"values":[["question","option_a","option_b","correct_option"],["Q","A","B","A"]]}]}`

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if r.URL.Query().Get("ranges") == "Meta" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(payload))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"properties":{"title":"T"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Questions"}}]}`))
		}))
		defer srv.Close()

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-r49", srv.URL)
				if !errors.Is(err, ErrCSVRowTooLarge) {
					t.Errorf("expected ErrCSVRowTooLarge, got %v", err)
				}
				if err != nil && !strings.Contains(err.Error(), "parse Meta CSV") {
					t.Errorf("expected wrapped Meta CSV context, got %v", err)
				}
			}()
		}
		wg.Wait()
	})
}
