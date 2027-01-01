package qr

import (
	"testing"
)

func TestQREdgesR44SanitizeAndETagHelpers(t *testing.T) {
	t.Run("sanitize_host_edge_cases", func(t *testing.T) {
		if sanitizeHost("") != "" {
			t.Error("expected empty")
		}
		if sanitizeHost("host, proxy1, proxy2") != "host" {
			t.Errorf("got %q", sanitizeHost("host, proxy1, proxy2"))
		}
		if sanitizeHost("a\x01b") != "" {
			t.Error("expected empty for control char")
		}
		if sanitizeHost("example.com") != "example.com" {
			t.Errorf("expected example.com, got %q", sanitizeHost("example.com"))
		}
	})

	t.Run("sanitize_prefix_edge_cases", func(t *testing.T) {
		if sanitizePrefix("") != "" {
			t.Error("expected empty")
		}
		if sanitizePrefix("/prefix/, other") != "/prefix" {
			t.Errorf("got %q", sanitizePrefix("/prefix/, other"))
		}
		if sanitizePrefix("abc") != "" {
			t.Error("expected empty for missing leading slash")
		}
		if sanitizePrefix("//foo") != "" {
			t.Error("expected empty for double slash prefix")
		}
	})

	t.Run("if_none_match_edge_cases", func(t *testing.T) {
		if ifNoneMatchMatches("", `"etag"`) {
			t.Error("expected false for empty header")
		}
		if ifNoneMatchMatches(`"other", "etag"`, `"etag"`) != true {
			t.Error("expected true for matching tag in list")
		}
		if ifNoneMatchMatches(`*`, `"etag"`) != true {
			t.Error("expected true for *")
		}
	})
}
