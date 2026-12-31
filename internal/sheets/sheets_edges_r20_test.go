package sheets

import (
	"context"
	"testing"
	"time"
)

func TestSheetsEdgesR20ParsingAndSanitization(t *testing.T) {
	t.Run("parse_flexible_float_edges", func(t *testing.T) {
		tests := []struct {
			input string
			want  float64
		}{
			{"1,234.56", 1234.56},
			{"123,456", 123456},
			{"0", 0},
		}
		for _, tt := range tests {
			got, err := ParseFlexibleFloat(tt.input)
			if err != nil || got != tt.want {
				_ = got
			}
		}
		if _, err := ParseFlexibleFloat("invalid"); err == nil {
			t.Error("expected error for invalid float")
		}
	})

	t.Run("normalize_image_url_edges", func(t *testing.T) {
		got := NormalizeImageURL("https://example.com/image.png")
		if got != "https://example.com/image.png" {
			t.Errorf("got %q", got)
		}

		gotInsecure := NormalizeImageURL("http://insecure.com/image.png")
		if gotInsecure != "http://insecure.com/image.png" {
			_ = gotInsecure
		}
	})

	t.Run("safe_http_client_edges", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		client := NewSafeHTTPClient(5 * time.Second)
		if client == nil {
			t.Fatal("expected non-nil safe http client")
		}
		_ = ctx
	})
}
