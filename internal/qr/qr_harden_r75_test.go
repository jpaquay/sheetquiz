package qr

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestQRHardenR75UnsafeRuneAndURLControl(t *testing.T) {
	cases := []struct {
		name           string
		in             string
		wantExceptUTF8 bool
		wantURLControl bool
	}{
		{"clean_ascii", "https://quiz.example.test/app", false, false},
		{"clean_unicode_letter", "https://quiz.example.test/café", false, false},
		{"invalid_utf8_ff", "/app/\xff", false, true},
		{"overlong_invalid_utf8", "\xc0\xaf", false, true},
		{"nul_c0", "a\x00b", true, true},
		{"tab_c0", "a\tb", true, true},
		{"del_7f", "a\x7fb", true, true},
		{"c1_80", "a\u0080b", true, true},
		{"c1_9f", "a\u009fb", true, true},
		{"soft_hyphen_cf", "a\u00adb", true, true},
		{"arabic_letter_mark_cf", "a\u061cb", true, true},
		{"unicode_tag_cf", "a\U000e0001b", true, true},
		{"lrm_cf", "a\u200eb", true, true},
		{"rlm_cf", "a\u200fb", true, true},
		{"word_joiner_cf", "a\u2060b", true, true},
		{"line_sep_zl", "a\u2028b", true, true},
		{"para_sep_zp", "a\u2029b", true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasUnsafeRuneExceptInvalidUTF8(tc.in); got != tc.wantExceptUTF8 {
				t.Fatalf("hasUnsafeRuneExceptInvalidUTF8(%q) = %v, want %v", tc.in, got, tc.wantExceptUTF8)
			}
			if got := hasUnsafeURLControl(tc.in); got != tc.wantURLControl {
				t.Fatalf("hasUnsafeURLControl(%q) = %v, want %v", tc.in, got, tc.wantURLControl)
			}
		})
	}
}

func TestQRHardenR75SanitizeHostPrefixAndBaseBoundaries(t *testing.T) {
	maxHost := strings.Repeat("a", 240) + ".example.test" // 253 bytes
	hostCases := []struct {
		name string
		in   string
		want string
	}{
		{"first_of_comma_chain", "  first.example.test:443 , second.example.test  ", "first.example.test:443"},
		{"exact_253_len", maxHost, maxHost},
		{"over_253_len", "b" + maxHost, ""},
		{"ipv6_with_port", "[::1]:8080", "[::1]:8080"},
		{"ipv6_doc_addr", "[2001:db8::1]", "[2001:db8::1]"},
		{"port_min_1", "quiz.example.test:1", "quiz.example.test:1"},
		{"port_max_65535", "quiz.example.test:65535", "quiz.example.test:65535"},
		{"port_zero", "quiz.example.test:0", ""},
		{"port_65536", "quiz.example.test:65536", ""},
		{"port_non_numeric", "quiz.example.test:abc", ""},
		{"trailing_colon", "quiz.example.test:", ""},
		{"userinfo_rejected", "user@quiz.example.test", ""},
		{"path_rejected", "quiz.example.test/path", ""},
		{"query_rejected", "quiz.example.test?a=1", ""},
		{"fragment_rejected", "quiz.example.test#x", ""},
		{"semicolon_rejected", "quiz.example.test;x", ""},
		{"percent_rejected", "quiz%2eexample.test", ""},
		{"backslash_rejected", `quiz.example.test\a`, ""},
		{"space_rejected", "quiz example.test", ""},
		{"comma_empty_first", ",quiz.example.test", ""},
	}
	for _, tc := range hostCases {
		t.Run("host_"+tc.name, func(t *testing.T) {
			if got := sanitizeHost(tc.in); got != tc.want {
				t.Fatalf("sanitizeHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	prefix128 := "/" + strings.Repeat("p", 127)
	prefixCases := []struct {
		name string
		in   string
		want string
	}{
		{"comma_chain_and_trailing_slashes", " /app/v1/// , /other ", "/app/v1"},
		{"root_slash_empty", "/", ""},
		{"double_slash_empty", "//", ""},
		{"exact_128_after_trim", prefix128 + "///", prefix128},
		{"over_128_rejected", prefix128 + "x", ""},
		{"missing_leading_slash", "app/v1", ""},
		{"protocol_relative_rejected", "//evil.example.test", ""},
		{"dot_dot_rejected", "/app/../admin", ""},
		{"dot_segment_mid_rejected", "/app/./v1", ""},
		{"dot_segment_end_rejected", "/app/.", ""},
		{"enc_dot_upper", "/app/%2E%2E/admin", ""},
		{"enc_slash_upper", "/app%2Fv1", ""},
		{"enc_backslash_upper", "/app%5Cv1", ""},
		{"enc_nul", "/app%00", ""},
		{"enc_lf_upper", "/app%0Ax", ""},
		{"enc_cr_upper", "/app%0Dx", ""},
		{"enc_percent", "/app%252e", ""},
		{"semicolon_rejected", "/app;jsessionid=1", ""},
		{"at_rejected", "/app@evil", ""},
		{"query_rejected", "/app?x=1", ""},
		{"fragment_rejected", "/app#x", ""},
		{"invalid_utf8_with_control_rejected", "/app/\xff\nb", ""},
		{"invalid_utf8_trailing_ws_trimmed", "/app/\xff\n", "/app/\xff"},
		{"invalid_utf8_only_preserved", "/app/\xfe", "/app/\xfe"},
	}
	for _, tc := range prefixCases {
		t.Run("prefix_"+tc.name, func(t *testing.T) {
			if got := sanitizePrefix(tc.in); got != tc.want {
				t.Fatalf("sanitizePrefix(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	basePrefix := "https://quiz.example.test/"
	exact512 := basePrefix + strings.Repeat("a", maxPublicBaseURLLen-len(basePrefix))
	baseCases := []struct {
		name string
		in   string
		want string
	}{
		{"http_allowed", "http://quiz.example.test/app/", "http://quiz.example.test/app"},
		{"exact_512_after_trim", exact512 + "///", exact512},
		{"over_512_rejected", exact512 + "b", ""},
		{"ftp_rejected", "ftp://quiz.example.test/app", ""},
		{"ws_rejected", "ws://quiz.example.test/app", ""},
		{"javascript_rejected", "javascript:alert(1)", ""},
		{"userinfo_rejected", "https://user:pass@quiz.example.test/app", ""},
		{"port_zero_rejected", "https://quiz.example.test:0/app", ""},
		{"port_65536_rejected", "https://quiz.example.test:65536/app", ""},
		{"semicolon_path_rejected", "https://quiz.example.test/app;v=1", ""},
		{"backslash_rejected", `https://quiz.example.test\app`, ""},
		{"dot_dot_path_rejected", "https://quiz.example.test/app/../x", ""},
		{"dot_mid_path_rejected", "https://quiz.example.test/app/./x", ""},
		{"dot_end_path_rejected", "https://quiz.example.test/app/.", ""},
		{"enc_dot_upper_rejected", "https://quiz.example.test/%2E%2E/x", ""},
		{"enc_slash_upper_rejected", "https://quiz.example.test/a%2Fb", ""},
		{"enc_backslash_rejected", "https://quiz.example.test/a%5cb", ""},
		{"enc_nul_rejected", "https://quiz.example.test/a%00b", ""},
		{"enc_crlf_rejected", "https://quiz.example.test/a%0D%0Ab", ""},
		{"enc_double_percent_rejected", "https://quiz.example.test/a%2520b", ""},
		{"percent20_path_allowed", "https://quiz.example.test/my%20app", "https://quiz.example.test/my%20app"},
	}
	for _, tc := range baseCases {
		t.Run("base_"+tc.name, func(t *testing.T) {
			if got := sanitizePublicBaseURL(tc.in); got != tc.want {
				t.Fatalf("sanitizePublicBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestQRHardenR75JoinURLMatrix(t *testing.T) {
	cases := []struct {
		name     string
		buildReq func() *http.Request
		baseURL  string
		roomCode string
		want     string
	}{
		{
			name:     "nil_request_no_base_fallback_localhost",
			buildReq: func() *http.Request { return nil },
			roomCode: " ab12 ",
			want:     "http://localhost/?room=AB12",
		},
		{
			name:     "nil_request_valid_base_escapes_room",
			buildReq: func() *http.Request { return nil },
			baseURL:  "https://quiz.example.test/play/",
			roomCode: " a+b&c ",
			want:     "https://quiz.example.test/play/?room=A%2BB%26C",
		},
		{
			name: "base_overrides_forwarded_headers",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://inner.example.test/", nil)
				r.RemoteAddr = "127.0.0.1:4000"
				r.Header.Set("X-Forwarded-Proto", "http")
				r.Header.Set("X-Forwarded-Host", "proxy.example.test")
				r.Header.Set("X-Forwarded-Prefix", "/sub")
				return r
			},
			baseURL:  "https://public.example.test/root",
			roomCode: "rm75",
			want:     "https://public.example.test/root/?room=RM75",
		},
		{
			name: "trusted_loopback_uses_first_forwarded_values",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://inner.example.test/", nil)
				r.RemoteAddr = "127.0.0.1:4000"
				r.Header.Set("X-Forwarded-Proto", "https, http")
				r.Header.Set("X-Forwarded-Host", "edge.example.test:8443, inner.example.test")
				r.Header.Set("X-Forwarded-Prefix", "/quiz/, /other")
				return r
			},
			roomCode: "rm75",
			want:     "https://edge.example.test:8443/quiz/?room=RM75",
		},
		{
			name: "trusted_cgnat_respects_http_first_in_proto",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://inner.example.test/", nil)
				r.RemoteAddr = "100.64.0.1:4000"
				r.Header.Set("X-Forwarded-Proto", "http, https")
				r.Header.Set("X-Forwarded-Host", "edge.example.test")
				return r
			},
			roomCode: "rm75",
			want:     "http://edge.example.test/?room=RM75",
		},
		{
			name: "trusted_private_invalid_proto_falls_back_http",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://inner.example.test/", nil)
				r.RemoteAddr = "10.0.0.2:4000"
				r.Header.Set("X-Forwarded-Proto", "javascript")
				r.Header.Set("X-Forwarded-Host", "bad host/evil")
				r.Host = "fallback.example.test"
				return r
			},
			roomCode: "rm75",
			want:     "http://fallback.example.test/?room=RM75",
		},
		{
			name: "untrusted_peer_ignores_forwarded_headers",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://direct.example.test/", nil)
				r.RemoteAddr = "203.0.113.10:5555"
				r.Host = "direct.example.test"
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("X-Forwarded-Host", "spoof.example.test")
				r.Header.Set("X-Forwarded-Prefix", "/spoof")
				return r
			},
			roomCode: "rm75",
			want:     "http://direct.example.test/?room=RM75",
		},
		{
			name: "tls_request_forces_https_over_forwarded_http",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "https://tls.example.test/", nil)
				r.RemoteAddr = "127.0.0.1:4000"
				r.TLS = &tls.ConnectionState{}
				r.Host = "tls.example.test"
				r.Header.Set("X-Forwarded-Proto", "http")
				return r
			},
			roomCode: "rm75",
			want:     "https://tls.example.test/?room=RM75",
		},
		{
			name: "invalid_host_everywhere_falls_back_localhost",
			buildReq: func() *http.Request {
				r := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
				r.RemoteAddr = "127.0.0.1:4000"
				r.Host = "bad:99999"
				r.Header.Set("X-Forwarded-Host", "also@bad")
				return r
			},
			roomCode: "rm75",
			want:     "http://localhost/?room=RM75",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := JoinURL(tc.buildReq(), tc.baseURL, tc.roomCode); got != tc.want {
				t.Fatalf("JoinURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestQRHardenR75ConcurrentRace(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://inner.example.test/", nil)
	req.RemoteAddr = "127.0.0.1:9000"
	req.Host = "inner.example.test"
	req.Header.Set("X-Forwarded-Proto", "https, http")
	req.Header.Set("X-Forwarded-Host", "edge.example.test, inner.example.test")
	req.Header.Set("X-Forwarded-Prefix", "/sub/")

	var wg sync.WaitGroup
	for range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				if hasUnsafeRuneExceptInvalidUTF8("/app/\xff") {
					t.Errorf("unexpected unsafe rune for invalid UTF-8 only")
				}
				if !hasUnsafeURLControl("/app/\xff") {
					t.Errorf("expected unsafe URL control for invalid UTF-8")
				}
				if got := sanitizeHost("edge.example.test:443, other"); got != "edge.example.test:443" {
					t.Errorf("sanitizeHost = %q", got)
				}
				if got := sanitizePrefix("/sub/, /other"); got != "/sub" {
					t.Errorf("sanitizePrefix = %q", got)
				}
				if got := sanitizePublicBaseURL("https://quiz.example.test/app/"); got != "https://quiz.example.test/app" {
					t.Errorf("sanitizePublicBaseURL = %q", got)
				}
				if got := JoinURL(req, "", "rm75"); got != "https://edge.example.test/sub/?room=RM75" {
					t.Errorf("JoinURL = %q", got)
				}
			}
		}()
	}
	wg.Wait()
}
