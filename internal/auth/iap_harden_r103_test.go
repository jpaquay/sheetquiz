package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIAPHardenR103Edges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()

	t.Run("is_lower_hex_and_unsafe_header_rune", func(t *testing.T) {
		if !isLowerHex("abcdef0123456789") {
			t.Error("expected valid lower hex")
		}
		if isLowerHex("ABCDEF0123456789") {
			t.Error("expected uppercase hex to be rejected as lower hex")
		}
		if isLowerHex("not-hex!") {
			t.Error("expected non-hex to be rejected")
		}

		if !hasUnsafeHeaderRune("header\nvalue") {
			t.Error("expected newline in header to be unsafe")
		}
		if hasUnsafeHeaderRune("safe-header-value_123") {
			t.Error("expected clean header value to be safe")
		}
	})

	t.Run("skew_and_proxy_assertion_message", func(t *testing.T) {
		if !isExpiredWithSkew(80, 150, 60) {
			t.Error("expected expired with skew check to succeed")
		}
		if !isFutureWithSkew(150, 100, 30) {
			t.Error("expected future with skew check to succeed")
		}

		msg := proxyAssertionMessage("1880000000", "dummy-jwt")
		if msg == "" {
			t.Error("expected non-empty proxy assertion message")
		}
	})

	t.Run("parse_admin_emails_and_allowed", func(t *testing.T) {
		admins := ParseAdminEmails("  Admin1@Example.com , admin2@example.com  ")
		v := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "aud-r103",
			AdminEmails: admins,
		})
		v.now = func() time.Time { return base }

		if !v.IsAllowedEmail("admin1@example.com") {
			t.Error("expected normalized admin email to be allowed")
		}
		if v.IsAllowedEmail("stranger@example.com") {
			t.Error("expected stranger email to not be allowed")
		}
	})

	t.Run("verify_request_missing_header_returns_error", func(t *testing.T) {
		v := NewIAPVerifier(IAPConfig{
			Required:    false,
			Audience:    "aud-r103",
			AdminEmails: ParseAdminEmails("admin@example.com"),
		})
		v.now = func() time.Time { return base }

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		_, err := v.VerifyRequest(context.Background(), req)
		if err == nil {
			t.Error("expected error when IAP assertion header is missing")
		}
	})
}
