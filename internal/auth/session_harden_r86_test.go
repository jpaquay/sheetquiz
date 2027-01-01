package auth

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDecodeStrictJSONObjectR86(t *testing.T) {
	t.Run("valid_object", func(t *testing.T) {
		var dst map[string]any
		data := []byte(`{"name":"test","count":42}`)
		err := decodeStrictJSONObject(data, []string{"name", "count"}, &dst)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dst["name"] != "test" || dst["count"].(float64) != 42 {
			t.Fatalf("unexpected decoded values: %v", dst)
		}
	})

	t.Run("duplicate_keys", func(t *testing.T) {
		var dst map[string]any
		data := []byte(`{"key":"val","key":"dup"}`)
		err := decodeStrictJSONObject(data, []string{"key"}, &dst)
		if err == nil {
			t.Fatal("expected error on duplicate JSON key, got nil")
		}
	})

	t.Run("non_canonical_casing", func(t *testing.T) {
		var dst map[string]any
		data := []byte(`{"Email":"test@example.com"}`)
		err := decodeStrictJSONObject(data, []string{"email"}, &dst)
		if err == nil {
			t.Fatal("expected error on non-canonical key casing, got nil")
		}
	})

	t.Run("invalid_utf8", func(t *testing.T) {
		var dst map[string]any
		data := []byte{'{', '"', 'k', '"', ':', '"', 0xff, '"', '}'}
		err := decodeStrictJSONObject(data, []string{"k"}, &dst)
		if err == nil {
			t.Fatal("expected error on invalid UTF-8 JSON, got nil")
		}
	})

	t.Run("non_object_root_array", func(t *testing.T) {
		var dst []any
		data := []byte(`[1,2,3]`)
		err := decodeStrictJSONObject(data, nil, &dst)
		if err == nil {
			t.Fatal("expected error when root is not a JSON object, got nil")
		}
	})

	t.Run("trailing_data", func(t *testing.T) {
		var dst map[string]any
		data := []byte(`{"a":1} {"b":2}`)
		err := decodeStrictJSONObject(data, []string{"a"}, &dst)
		if err == nil {
			t.Fatal("expected error on trailing JSON data, got nil")
		}
	})
}

func TestProxyAndHTTPSHelpersR86(t *testing.T) {
	t.Run("is_trusted_proxy_addr_edges", func(t *testing.T) {
		cases := []struct {
			addr string
			want bool
		}{
			{"127.0.0.1:8080", true},
			{"::1", true},
			{"10.0.0.1:1234", true},
			{"192.168.1.100:80", true},
			{"172.16.0.5:443", true},
			{"100.64.0.1:5000", true},
			{"100.127.255.254:80", true},
			{"8.8.8.8:53", false},
			{"1.1.1.1:443", false},
			{"203.0.113.5:80", false},
			{"not-an-ip", false},
			{"", false},
		}
		for _, tc := range cases {
			if got := IsTrustedProxyAddr(tc.addr); got != tc.want {
				t.Errorf("IsTrustedProxyAddr(%q) = %v, want %v", tc.addr, got, tc.want)
			}
		}
	})

	t.Run("is_https_edges", func(t *testing.T) {
		if IsHTTPS(nil) {
			t.Fatal("IsHTTPS(nil) should be false")
		}

		reqTLS := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		reqTLS.TLS = &tls.ConnectionState{}
		if !IsHTTPS(reqTLS) {
			t.Fatal("IsHTTPS should return true when req.TLS is set")
		}

		reqUntrusted := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		reqUntrusted.RemoteAddr = "203.0.113.99:1234"
		reqUntrusted.Header.Set("X-Forwarded-Proto", "https")
		if IsHTTPS(reqUntrusted) {
			t.Fatal("IsHTTPS should ignore X-Forwarded-Proto from untrusted RemoteAddr")
		}

		reqTrusted := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		reqTrusted.RemoteAddr = "10.0.0.2:1234"
		reqTrusted.Header.Set("X-Forwarded-Proto", "HTTPS")
		if !IsHTTPS(reqTrusted) {
			t.Fatal("IsHTTPS should trust X-Forwarded-Proto from trusted private RemoteAddr")
		}

		reqComma := httptest.NewRequest(http.MethodGet, "http://example.com/", nil)
		reqComma.RemoteAddr = "127.0.0.1:1234"
		reqComma.Header.Set("X-Forwarded-Proto", "http, https")
		if IsHTTPS(reqComma) {
			t.Fatal("IsHTTPS should evaluate first element of comma-separated X-Forwarded-Proto")
		}
	})
}

func TestTokenInvalidCharsAndMacVerificationR86(t *testing.T) {
	s, err := NewSigner("dummy-secret-r86")
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	invalidStrs := []string{
		"ROOM\x00CODE",
		"ROOM|CODE",
		"ROOM\x7fCODE",
		"  ",
		"",
	}
	for _, raw := range invalidStrs {
		if !hasInvalidTokenChars(raw) && raw != "" {
			t.Errorf("expected hasInvalidTokenChars(%q) = true", raw)
		}
		if s.SignHost(raw) != "" {
			t.Errorf("SignHost(%q) should return empty string", raw)
		}
	}
}
