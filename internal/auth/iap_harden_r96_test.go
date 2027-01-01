package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestIAPHardenR96VerifierEdges(t *testing.T) {
	base := time.Unix(1_880_000_000, 0).UTC()
	v := NewIAPVerifier(IAPConfig{
		Required:          true,
		Audience:          "aud-r96",
		AdminEmails:       ParseAdminEmails("admin@example.invalid"),
		ProxySharedSecret: []byte("proxy-secret-r96-material-32bytes!"),
	})
	v.now = func() time.Time { return base }

	t.Run("single_header_value_conflicting_duplicates", func(t *testing.T) {
		h := http.Header{}
		h.Add("X-Test", "value1")
		h.Add("X-Test", "value2")

		val, ok := singleHeaderValue(h, "X-Test")
		if ok || val != "" {
			t.Fatalf("expected conflicting header values to return ok=false, got ok=%v val=%q", ok, val)
		}
	})

	t.Run("verify_proxy_assertion_malformed_auth", func(t *testing.T) {
		jwt := "dummy.iap.jwt.r96"
		secret := []byte("proxy-secret-r96-material-32bytes!")

		// Malformed separator or empty parts
		if VerifyProxyAssertion(secret, jwt, "invalid-auth-format", base) {
			t.Fatal("expected failure for malformed proxy auth")
		}

		// Non-hex HMAC part
		if VerifyProxyAssertion(secret, jwt, "1880000000.not-hex-signature-string-here", base) {
			t.Fatal("expected failure for non-hex proxy auth signature")
		}
	})

	t.Run("verifier_unconfigured_audience_fails_closed", func(t *testing.T) {
		vNoAud := NewIAPVerifier(IAPConfig{
			Required:    true,
			Audience:    "", // Empty audience
			AdminEmails: ParseAdminEmails("admin@example.invalid"),
		})
		vNoAud.now = func() time.Time { return base }

		req := httptest.NewRequest(http.MethodGet, "/admin", nil)
		req.Header.Set(IAPAssertionHeader, "header.payload.sig")

		// Even if token was valid, empty audience must fail closed
		// Here token verify will fail at key lookup or parsing first anyway,
		// but matchesAudience("") explicitly returns false.
		if vNoAud.matchesAudience("any-aud") {
			t.Fatal("expected empty audience config to reject all audiences")
		}
	})
}
