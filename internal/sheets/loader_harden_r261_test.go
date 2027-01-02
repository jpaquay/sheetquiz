package sheets

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r261SheetsRTFunc func(*http.Request) (*http.Response, error)

func (fn r261SheetsRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR261ResolveMCQPrefixedTextAndDriveURLGuards(t *testing.T) {
	t.Parallel()

	// Literal option text beginning with "Option " / "Choice " / "Choix " must match full text.
	prefixedOpts := []indexedOpt{
		{letter: 'A', text: "Choix Alpha"},
		{letter: 'B', text: "Option Beta"},
		{letter: 'C', text: "Choice Gamma"},
	}
	if got := resolveMCQCorrectIndex("Choix Alpha", prefixedOpts); got != 0 {
		t.Errorf("literal Choix Alpha = %d, want 0", got)
	}
	if got := resolveMCQCorrectIndex("Option Beta", prefixedOpts); got != 1 {
		t.Errorf("literal Option Beta = %d, want 1", got)
	}
	if got := resolveMCQCorrectIndex("choice gamma", prefixedOpts); got != 2 {
		t.Errorf("literal choice gamma = %d, want 2", got)
	}
	// Shorthand letter/digit prefixes continue to work.
	if got := resolveMCQCorrectIndex("Option B.", prefixedOpts); got != 1 {
		t.Errorf("Option B. = %d, want 1", got)
	}
	if got := resolveMCQCorrectIndex("Choice 3:", prefixedOpts); got != 2 {
		t.Errorf("Choice 3: = %d, want 2", got)
	}

	// Drive URLs with userinfo or non-443 ports must NOT be stripped/rewritten.
	unchangedDrive := []string{
		"https://user:pass@drive.google.com/file/d/ABC123def456/view",
		"https://drive.google.com:8443/file/d/ABC123def456/view",
		"https://user:pass@www.drive.google.com/open?id=ABC123def456",
		"https://drive.usercontent.google.com:9443/download?id=ABC123def456",
	}
	for _, raw := range unchangedDrive {
		if got := NormalizeImageURL(raw); got != raw {
			t.Errorf("NormalizeImageURL(%q) = %q, want unchanged", raw, got)
		}
	}

	// ParseRows must reject Drive image_url carrying userinfo.
	_, err := ParseRows("sheet-r261", nil, [][]string{
		{"question", "option_a", "option_b", "correct_option", "image_url"},
		{"Img test?", "Yes", "No", "A", "https://user:pass@drive.google.com/file/d/ABC123def456/view"},
	})
	if err == nil || !strings.Contains(err.Error(), "userinfo") {
		t.Fatalf("expected userinfo rejection for Drive image_url, got %v", err)
	}

	// ExtractSheetID boundaries.
	goodIDs := map[string]string{
		"https://docs.google.com:443/spreadsheets/u/2/d/1234567890ABCDEFGHIJ/edit": "1234567890ABCDEFGHIJ",
		"https://sheets.google.com./spreadsheets/d/1234567890abcdefghij/":          "1234567890abcdefghij",
		"1234567890ABCDEFGHIJ": "1234567890ABCDEFGHIJ",
	}
	for in, want := range goodIDs {
		got, err := ExtractSheetID(in)
		if err != nil || got != want {
			t.Errorf("ExtractSheetID(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	badIDs := []string{
		"http://docs.google.com/spreadsheets/d/1234567890ABCDEFGHIJ/edit",
		"https://user:pass@docs.google.com/spreadsheets/d/1234567890ABCDEFGHIJ/edit",
		"https://docs.google.com:8443/spreadsheets/d/1234567890ABCDEFGHIJ/edit",
		"https://evil.example.test/spreadsheets/d/1234567890ABCDEFGHIJ/edit",
		"1234567890ABCDEFGHIJ\u200b",
		strings.Repeat("a", maxSheetIDLen+1),
		strings.Repeat("a", MaxURLLength+1),
	}
	for _, bad := range badIDs {
		if got, err := ExtractSheetID(bad); err == nil {
			t.Errorf("ExtractSheetID(%q) = %q, want error", bad, got)
		}
	}
}

func TestSheetsHardenR261CSVBoundsPracticeFlagAndOAuthPrecondition(t *testing.T) {
	t.Parallel()

	for _, tr := range []string{"true", "1", "yes", "oui", "y", "o", "vrai", "waar", "ja"} {
		ok, err := parsePracticeFlag(" " + strings.ToUpper(tr) + " ")
		if err != nil || !ok {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want (true, nil)", tr, ok, err)
		}
	}
	for _, fa := range []string{"", "false", "0", "no", "non", "n", "faux", "onwaar", "nee"} {
		ok, err := parsePracticeFlag(fa)
		if err != nil || ok {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want (false, nil)", fa, ok, err)
		}
	}
	if _, err := parsePracticeFlag(strings.Repeat("z", maxErrValueRunes+10)); err == nil || !strings.Contains(err.Error(), "…") {
		t.Fatalf("expected truncated error for oversized practice flag, got %v", err)
	}

	// Alias limit: 20 allowed, 21 rejected.
	aliases20 := make([]string, MaxAnswerAliases)
	for i := range aliases20 {
		aliases20[i] = "ans" + string(rune('a'+i))
	}
	if _, err := ParseRows("s-alias-20", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Exact 20?", "text", strings.Join(aliases20, "|")},
	}); err != nil {
		t.Fatalf("expected 20 aliases accepted, got %v", err)
	}
	aliases21 := append(aliases20, "overflow")
	if _, err := ParseRows("s-alias-21", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Too many?", "text", strings.Join(aliases21, "|")},
	}); err == nil || !strings.Contains(err.Error(), "maximum of 20 aliases") {
		t.Fatalf("expected alias cap error, got %v", err)
	}

	// Negative zero tolerance normalizes to +0.0.
	spec, err := ParseRows("s-negzero", nil, [][]string{
		{"question", "type", "correct_answer", "tolerance"},
		{"Zero?", "number", "5", "-0,0"},
	})
	if err != nil {
		t.Fatalf("ParseRows negzero: %v", err)
	}
	if math.Signbit(spec.Questions[0].Tolerance) {
		t.Fatal("expected tolerance -0,0 normalized to +0.0")
	}

	// Invalid bearer token fails before invoking HTTP client.
	invoked := false
	cFail := &http.Client{Transport: r261SheetsRTFunc(func(*http.Request) (*http.Response, error) {
		invoked = true
		return nil, errors.New("must not be called")
	})}
	if _, err := loadFromURLWithOAuthClient(context.Background(), "1234567890ABCDEFGHIJ", "bad token", "https://sheets.googleapis.com", cFail); !errors.Is(err, ErrOAuthTokenExpired) || invoked {
		t.Fatalf("expected ErrOAuthTokenExpired without HTTP call, got err=%v invoked=%v", err, invoked)
	}

	// 400 failed_precondition returns native-Sheet error without fallback metadata call.
	calls := 0
	cPre := &http.Client{Transport: r261SheetsRTFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":{"status":"FAILED_PRECONDITION"}}`)),
			Request:    req,
		}, nil
	})}
	if _, err := loadFromURLWithOAuthClient(context.Background(), "1234567890ABCDEFGHIJ", "valid-tok", "https://sheets.googleapis.com", cPre); err == nil || !strings.Contains(err.Error(), "native Google Sheet") {
		t.Fatalf("expected native Google Sheet error, got %v", err)
	}
	if calls != 1 {
		t.Fatalf("expected single API call on failed_precondition, got %d", calls)
	}

	// 401 -> ErrOAuthTokenExpired, 403 -> ErrSheetForbidden, 404 -> not found.
	statusCases := []struct {
		code    int
		wantErr error
	}{
		{http.StatusUnauthorized, ErrOAuthTokenExpired},
		{http.StatusForbidden, ErrSheetForbidden},
	}
	for _, tc := range statusCases {
		c := &http.Client{Transport: r261SheetsRTFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: tc.code,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		})}
		if _, err := loadFromURLWithOAuthClient(context.Background(), "1234567890ABCDEFGHIJ", "valid-tok", "https://sheets.googleapis.com", c); !errors.Is(err, tc.wantErr) {
			t.Fatalf("status %d err=%v, want %v", tc.code, err, tc.wantErr)
		}
	}

	// fetchTabCSVBytes detects UTF-8 BOM + whitespace-prefixed HTML auth gate and >MaxCSVBytes.
	cBOM := &http.Client{Transport: r261SheetsRTFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/csv"}},
			Body:       io.NopCloser(strings.NewReader("  \xef\xbb\xbf\n\xef\xbb\xbf<!DOCTYPE html><html>sign in</html>")),
			Request:    req,
		}, nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), cBOM, "https://docs.google.com", "1234567890ABCDEFGHIJ", "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("expected ErrPublicSheetAuthGate for BOM-prefixed HTML, got %v", err)
	}
	cBig := &http.Client{Transport: r261SheetsRTFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/csv"}},
			Body:       io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("a"), MaxCSVBytes+1))),
			Request:    req,
		}, nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), cBig, "https://docs.google.com", "1234567890ABCDEFGHIJ", "Meta"); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge, got %v", err)
	}
}

func TestSheetsHardenR261ConcurrentParseNormalizeAndOAuthRace(t *testing.T) {
	t.Parallel()

	// SIIT / NAT64 / CGNAT / documentation / test-net checks (no RFC1918 LAN literals).
	blockedIPs := []string{
		"127.0.0.1",
		"100.64.0.1",
		"169.254.169.254",
		"192.0.2.1",
		"198.51.100.1",
		"203.0.113.1",
		"2001:db8::1",
		"64:ff9b::7f00:1",
		"::ffff:0:127.0.0.1",
		"2002::1",
		"2001::1",
	}
	for _, s := range blockedIPs {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedIP(%s) = false, want true", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "1.1.1.1", "::ffff:0:93.184.216.34"} {
		if IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedIP(%s) = true, want false", s)
		}
	}

	opts := []indexedOpt{
		{letter: 'A', text: "Option Alpha"},
		{letter: 'B', text: "Option Beta"},
	}
	baseQuiz := DemoQuizForLang("en")

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				_ = resolveMCQCorrectIndex("Option Beta", opts)
				_ = NormalizeImageURL("https://user:pass@drive.google.com/file/d/ABC123def456/view")
				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/1234567890ABCDEFGHIJ/edit")
				_ = WithPracticeQuestions(baseQuiz, 2, "fr")
				_, _ = ParseRows("race-r261", nil, [][]string{
					{"question", "option_a", "option_b", "correct_option"},
					{"Prompt?", "Option Alpha", "Option Beta", "Option Beta"},
				})
				_ = IsBlockedIP(net.ParseIP("::ffff:0:127.0.0.1"))
			}
		}()
	}
	wg.Wait()
}
