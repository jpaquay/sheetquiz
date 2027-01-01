package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIAPHardenR90HeaderAndCookieSkewEdges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r90",
		AdminEmails:       ParseAdminEmails("admin@example.invalid,admin2@example.invalid"),
		ProxySharedSecret: []byte("proxy-secret-r90-material-32bytes!"),
	})
	v.now = func() time.Time { return base }

	t.Run("parse_admin_emails_advanced_edges", func(t *testing.T) {
		set := ParseAdminEmails("ADMIN@EXAMPLE.INVALID,,  admin2@example.invalid , invalid email@example.invalid, user@ex\x00ample.invalid")
		if _, ok := set["admin@example.invalid"]; !ok {
			t.Fatal("expected admin@example.invalid")
		}
		if _, ok := set["admin2@example.invalid"]; !ok {
			t.Fatal("expected admin2@example.invalid")
		}
		if _, ok := set["invalid email@example.invalid"]; ok {
			t.Fatal("expected email with spaces to be rejected")
		}
		if _, ok := set["user@ex\x00ample.invalid"]; ok {
			t.Fatal("expected email with NUL byte to be rejected")
		}
	})

	t.Run("proxy_assertion_skew_boundary_exact", func(t *testing.T) {
		jwt := "dummy.iap.jwt.r90"
		assertion := SignProxyAssertion(v.proxyKey, jwt, base)

		// Exactly at +60s skew -> should pass
		if !VerifyProxyAssertion(v.proxyKey, jwt, assertion, base.Add(60*time.Second)) {
			t.Fatal("expected VerifyProxyAssertion to accept exactly +60s skew")
		}

		// At +61s skew -> should fail
		if VerifyProxyAssertion(v.proxyKey, jwt, assertion, base.Add(61*time.Second)) {
			t.Fatal("expected VerifyProxyAssertion to reject +61s skew")
		}

		// Exactly at -60s skew -> should pass
		if !VerifyProxyAssertion(v.proxyKey, jwt, assertion, base.Add(-60*time.Second)) {
			t.Fatal("expected VerifyProxyAssertion to accept exactly -60s skew")
		}

		// At -61s skew -> should fail
		if VerifyProxyAssertion(v.proxyKey, jwt, assertion, base.Add(-61*time.Second)) {
			t.Fatal("expected VerifyProxyAssertion to reject -61s skew")
		}
	})

	t.Run("verifier_unconfigured_or_missing_headers", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		identity, err := v.VerifyRequest(context.Background(), req)
		if err == nil || identity != nil {
			t.Fatalf("expected error when IAP headers are missing, got identity=%v err=%v", identity, err)
		}
	})
}
