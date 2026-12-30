package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jpaquay/sheetquiz/internal/auth"
	"github.com/jpaquay/sheetquiz/internal/sheets"
)

func TestPickerConfigAndGAParsers(t *testing.T) {
	if (pickerConfig{}).Enabled() {
		t.Error("empty pickerConfig should not be enabled")
	}
	if (pickerConfig{ClientID: "c", APIKey: "k"}).Enabled() {
		t.Error("incomplete pickerConfig should not be enabled")
	}
	if !(pickerConfig{ClientID: "c", APIKey: "k", AppID: "a"}).Enabled() {
		t.Error("complete pickerConfig should be enabled")
	}

	if got := parseGAMeasurementID(""); got != "" {
		t.Errorf("empty GA ID = %q, want empty", got)
	}
	if got := parseGAMeasurementID(" g-abc12345 "); got != "G-ABC12345" {
		t.Errorf("valid GA ID = %q, want G-ABC12345", got)
	}
	if got := parseGAMeasurementID("UA-12345-1"); got != "" {
		t.Errorf("invalid GA ID = %q, want empty", got)
	}

	if got := parseGACookieDomain(""); got != "" {
		t.Errorf("empty GA cookie domain = %q, want empty", got)
	}
	if got := parseGACookieDomain(" .Example.COM "); got != "example.com" {
		t.Errorf("valid GA cookie domain = %q, want example.com", got)
	}
	if got := parseGACookieDomain("localhost"); got != "" {
		t.Errorf("single-label GA cookie domain = %q, want empty", got)
	}
}

func TestStaticAndRewriteHelpers(t *testing.T) {
	html := `<script src="./app.js"></script><link href="./missing.css"><link href="./styles.css">`
	hashes := map[string]string{
		"app.js":     "abc123",
		"styles.css": "",
	}
	got := rewriteAssetURLs(html, hashes)
	want := `<script src="./app.js?v=abc123"></script><link href="./missing.css"><link href="./styles.css">`
	if got != want {
		t.Errorf("rewriteAssetURLs = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		ct   string
		want bool
	}{
		{"text/html; charset=utf-8", true},
		{"application/json", true},
		{"text/javascript", true},
		{"image/svg+xml", true},
		{"image/x-icon", true},
		{"image/vnd.microsoft.icon", true},
		{"image/png", false},
		{"application/octet-stream", false},
	} {
		if got := isCompressibleContentType(tc.ct); got != tc.want {
			t.Errorf("isCompressibleContentType(%q) = %v, want %v", tc.ct, got, tc.want)
		}
	}

	for _, tc := range []struct {
		name string
		raw  []byte
		want string
	}{
		{"index.html", nil, "text/html; charset=utf-8"},
		{"app.mjs", nil, "text/javascript; charset=utf-8"},
		{"main.css", nil, "text/css; charset=utf-8"},
		{"icon.svg", nil, "image/svg+xml"},
		{"logo.png", nil, "image/png"},
		{"favicon.ico", nil, "image/x-icon"},
		{"data.bin", []byte{0x00, 0x01, 0x02}, "application/octet-stream"},
	} {
		if got := contentTypeForPath(tc.name, tc.raw); got != tc.want {
			t.Errorf("contentTypeForPath(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}

	etag := `"deadbeef"`
	for _, tc := range []struct {
		hdr  string
		want bool
	}{
		{"", false},
		{"*", true},
		{`"other", W/"deadbeef"`, true},
		{`"other", "miss"`, false},
	} {
		if got := ifNoneMatchMatches(tc.hdr, etag); got != tc.want {
			t.Errorf("ifNoneMatchMatches(%q, %q) = %v, want %v", tc.hdr, etag, got, tc.want)
		}
	}
	if ifNoneMatchMatches(`"deadbeef"`, "") {
		t.Error("empty etag must not match")
	}
}

func TestSynthesizeMetaCSVAndSanitizers(t *testing.T) {
	if got, err := synthesizeMetaCSV("  ", "", 0); err != nil || got != "" {
		t.Fatalf("empty synthesizeMetaCSV = (%q, %v), want (\"\", nil)", got, err)
	}
	got, err := synthesizeMetaCSV(" My Quiz ", "speed", 25)
	if err != nil {
		t.Fatalf("synthesizeMetaCSV: %v", err)
	}
	want := "title,default_time_sec,scoring_mode\nMy Quiz,25,speed\n"
	if got != want {
		t.Errorf("synthesizeMetaCSV = %q, want %q", got, want)
	}

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{"plain", "plain"},
		{"=SUM(A1:A2)", "'=SUM(A1:A2)"},
		{"+123", "'+123"},
		{"-1", "'-1"},
		{"@cmd", "'@cmd"},
		{"\tleading", "'\tleading"},
		{"  \v=1+1", "'  \v=1+1"},
		{"   normal", "   normal"},
	} {
		if got := sanitizeCSVCell(tc.in); got != tc.want {
			t.Errorf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"ABC123", "ABC123"},
		{"ab-12/cd!", "12"},
		{"lowercase-only!", "ROOM"},
		{"", "ROOM"},
	} {
		if got := sanitizeFilenameCode(tc.in); got != tc.want {
			t.Errorf("sanitizeFilenameCode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestErrorClassifiersAndOriginHelpers(t *testing.T) {
	for _, err := range []error{
		auth.ErrIAPMissingHeader,
		auth.ErrIAPUnauthorized,
		auth.ErrIAPInvalidToken,
		auth.ErrIAPUnknownKey,
		auth.ErrIAPInvalidAudience,
		auth.ErrIAPInvalidProxyAuth,
	} {
		if got := safeIAPErrorMessage(err); got != err.Error() {
			t.Errorf("safeIAPErrorMessage(%v) = %q, want %q", err, got, err.Error())
		}
	}
	if got := safeIAPErrorMessage(errors.New("sensitive internal detail")); got != "IAP verification unavailable" {
		t.Errorf("unexpected generic IAP error message: %q", got)
	}

	for _, tc := range []struct {
		name       string
		err        error
		wantStatus int
		wantMsg    string
	}{
		{"csv too large", sheets.ErrCSVTooLarge, http.StatusRequestEntityTooLarge, sheets.ErrCSVTooLarge.Error()},
		{"oauth expired", sheets.ErrOAuthTokenExpired, http.StatusUnauthorized, sheets.ErrOAuthTokenExpired.Error()},
		{"sheet forbidden", sheets.ErrSheetForbidden, http.StatusUnprocessableEntity, sheets.ErrSheetForbidden.Error()},
		{"auth gate", sheets.ErrPublicSheetAuthGate, http.StatusUnprocessableEntity, sheets.ErrPublicSheetAuthGate.Error()},
		{"url error", &url.Error{Op: "Get", URL: "https://example.com", Err: errors.New("boom")}, http.StatusBadGateway, "failed to fetch Google Sheet; verify the URL and sharing settings"},
		{"deadline", context.DeadlineExceeded, http.StatusBadGateway, "failed to fetch Google Sheet; verify the URL and sharing settings"},
		{"other", errors.New("bad csv header"), http.StatusUnprocessableEntity, "bad csv header"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, msg := classifySheetLoadError(tc.err)
			if status != tc.wantStatus || msg != tc.wantMsg {
				t.Errorf("classifySheetLoadError(%v) = (%d, %q), want (%d, %q)", tc.err, status, msg, tc.wantStatus, tc.wantMsg)
			}
		})
	}

	req := httptest.NewRequest(http.MethodPost, "https://app.example.com/api/rooms", nil)
	req.Host = "app.example.com"
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-Host", "fwd.example.com")
	if isTrustedOriginHost(req, "ftp://app.example.com", nil) {
		t.Error("non-http(s) origin must be rejected")
	}
	if !isTrustedOriginHost(req, "https://app.example.com", nil) {
		t.Error("same-host origin must be trusted")
	}
	if !isTrustedOriginHost(req, "https://fwd.example.com", nil) {
		t.Error("X-Forwarded-Host from trusted proxy must be trusted")
	}
	if !isTrustedOriginHost(req, "https://extra.example.com", []string{"extra.example.com"}) {
		t.Error("explicitly allowed host must be trusted")
	}
	if isTrustedOriginHost(req, "https://evil.example.com", []string{"extra.example.com"}) {
		t.Error("untrusted origin must be rejected")
	}
}

func TestAcceptsGzipAndIPHelpers(t *testing.T) {
	for _, tc := range []struct {
		hdr  string
		want bool
	}{
		{"", false},
		{"br, deflate", false},
		{"gzip", true},
		{"deflate, gzip;q=0.5", true},
		{"gzip;q=0", false},
		{"gzip; q=0.0, br", false},
		{"x-gzip", false},
	} {
		if got := acceptsGzip(tc.hdr); got != tc.want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", tc.hdr, got, tc.want)
		}
	}

	if got := normalizeRateLimitIP(nil); got != "unknown" {
		t.Errorf("normalizeRateLimitIP(nil) = %q, want unknown", got)
	}
	if got := normalizeRateLimitIP(net.ParseIP("::ffff:203.0.113.10")); got != "203.0.113.10" {
		t.Errorf("normalizeRateLimitIP(v4-mapped) = %q, want 203.0.113.10", got)
	}
	if got := normalizeRateLimitIP(net.ParseIP("2001:db8:abcd:0012::1234")); got != "2001:db8:abcd:12::" {
		t.Errorf("normalizeRateLimitIP(v6) = %q, want /64 prefix 2001:db8:abcd:12::", got)
	}

	if !isInternalProxyIP(nil) || !isInternalProxyIP(net.ParseIP("10.0.0.1")) || !isInternalProxyIP(net.ParseIP("100.64.0.5")) {
		t.Error("nil, private, and CGNAT IPs must be classified as internal")
	}
	if isInternalProxyIP(net.ParseIP("203.0.113.10")) {
		t.Error("public IP must not be classified as internal")
	}

	rTrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	rTrusted.RemoteAddr = "127.0.0.1:8080"
	rTrusted.Header.Set("X-Forwarded-For", "invalid, 198.51.100.42, 10.0.0.1")
	if got := clientIP(rTrusted); got != "198.51.100.42" {
		t.Errorf("clientIP(trusted with XFF) = %q, want 198.51.100.42", got)
	}

	rBareIP := httptest.NewRequest(http.MethodGet, "/", nil)
	rBareIP.RemoteAddr = "203.0.113.7"
	if got := clientIP(rBareIP); got != "203.0.113.7" {
		t.Errorf("clientIP(bare IP) = %q, want 203.0.113.7", got)
	}

	rEmpty := httptest.NewRequest(http.MethodGet, "/", nil)
	rEmpty.RemoteAddr = ""
	if got := clientIP(rEmpty); got != "unknown" {
		t.Errorf("clientIP(empty) = %q, want unknown", got)
	}

	rHostPort := httptest.NewRequest(http.MethodGet, "/", nil)
	rHostPort.RemoteAddr = "198.51.100.99:443"
	if got := clientIP(rHostPort); got != "198.51.100.99" {
		t.Errorf("clientIP(host:port) = %q, want 198.51.100.99", got)
	}

	// Verify no whitespace regression in string-based helper check.
	if strings.Contains(clientIP(rHostPort), ":") {
		t.Errorf("expected port stripped from clientIP, got %q", clientIP(rHostPort))
	}
}
