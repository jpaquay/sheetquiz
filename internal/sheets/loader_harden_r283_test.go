package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type r283RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r283RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR283NormalizeLangPracticeFlagAndExtractID(t *testing.T) {
	langCases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "", false},
		{"  FR-BE ", "fr", false},
		{"fr_CA", "fr", false},
		{"Français", "fr", false},
		{"EN-GB", "en", false},
		{"en_US", "en", false},
		{"anglais", "en", false},
		{"de", "", true},
	}
	for _, tc := range langCases {
		got, err := NormalizeQuizLang(tc.in)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("NormalizeQuizLang(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}

	for _, truthy := range []string{"true", "1", "yes", "oui", "y", "o", "vrai", "waar", "ja"} {
		if ok, err := parsePracticeFlag(" " + strings.ToUpper(truthy) + " "); err != nil || !ok {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want true", truthy, ok, err)
		}
	}
	for _, falsy := range []string{"", "false", "0", "no", "non", "n", "faux", "onwaar", "nee"} {
		if ok, err := parsePracticeFlag(falsy); err != nil || ok {
			t.Errorf("parsePracticeFlag(%q) = (%v, %v), want false", falsy, ok, err)
		}
	}
	if _, err := parsePracticeFlag("maybe"); err == nil {
		t.Fatal("expected error for invalid practice flag")
	}

	if !isAllowedSheetsHost("DOCS.GOOGLE.COM.") || !isAllowedSheetsHost("sheets.google.com") || isAllowedSheetsHost("evil.example.com") {
		t.Fatal("isAllowedSheetsHost mismatch")
	}
	validID := "1234567890ABCDEFGHIJ"
	if got, err := ExtractSheetID("https://docs.google.com.:443/spreadsheets/d/" + validID + "/edit?gid=0#top"); err != nil || got != validID {
		t.Fatalf("ExtractSheetID valid URL = (%q, %v)", got, err)
	}
	for _, bad := range []string{
		"",
		"http://docs.google.com/spreadsheets/d/" + validID + "/edit",
		"https://evil.example.com/spreadsheets/d/" + validID + "/edit",
		"short-id",
		strings.Repeat("a", maxSheetIDLen+1),
	} {
		if _, err := ExtractSheetID(bad); err == nil {
			t.Errorf("ExtractSheetID(%q) expected error", bad)
		}
	}
}

func TestSheetsHardenR283OAuthTabsAndFetchTabCSVGuards(t *testing.T) {
	if got := quoteSheetRange("Quiz '2027'"); got != "'Quiz ''2027'''" {
		t.Fatalf("quoteSheetRange = %q", got)
	}
	sheetID := "1234567890ABCDEFGHIJ"
	sheetURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	// Fallback to firstNonMeta tab using spreadsheet title as synthesized Meta.
	var mode string
	client := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch mode {
		case "first-non-meta":
			if strings.Contains(r.URL.Path, "values:batchGet") {
				if strings.Contains(r.URL.RawQuery, "ranges=Meta") {
					return &http.Response{StatusCode: http.StatusBadRequest, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"Unable to parse range"}}`))}, nil
				}
				body, _ := json.Marshal(map[string]any{
					"valueRanges": []map[string]any{
						{"values": [][]any{
							{"question", "type", "option_a", "option_b", "correct_option"},
							{"Capital?", "mcq", "Alpha", "Beta", "1"},
						}},
					},
				})
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			}
			meta, _ := json.Marshal(map[string]any{
				"properties": map[string]any{"title": "Fallback Title"},
				"sheets": []map[string]any{
					{"properties": map[string]any{"title": "   "}},
					{"properties": map[string]any{"title": "Items '1'"}},
				},
			})
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(meta)))}, nil
		case "no-tabs":
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"sheets":[{"properties":{"title":"   "}}]}`))}, nil
		case "meta-401":
			return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case "meta-403":
			return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case "meta-500":
			return &http.Response{StatusCode: http.StatusInternalServerError, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
		case "batch-missing-range":
			if strings.Contains(r.URL.Path, "values:batchGet") {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"valueRanges":[{"values":[["title"],["T"]]}]}`))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Question"}}]}`))}, nil
		case "batch-401":
			if strings.Contains(r.URL.Path, "values:batchGet") {
				return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"sheets":[{"properties":{"title":"Questions"}}]}`))}, nil
		default:
			return nil, errors.New("unexpected mode")
		}
	})}

	mode = "first-non-meta"
	spec, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-token", "https://api.example.com", client)
	if err != nil {
		t.Fatalf("first-non-meta unexpected err: %v", err)
	}
	if spec.Title != "Fallback Title" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}

	mode = "no-tabs"
	if _, err := resolveOAuthTabsAndFetch(nil, client, "https://api.example.com", sheetID, "dummy-oauth-token"); err == nil {
		t.Fatal("expected error when no non-empty tab exists")
	}
	mode = "meta-401"
	if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://api.example.com", sheetID, "dummy-oauth-token"); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("meta-401 err = %v, want ErrOAuthTokenExpired", err)
	}
	mode = "meta-403"
	if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://api.example.com", sheetID, "dummy-oauth-token"); !errors.Is(err, ErrSheetForbidden) {
		t.Fatalf("meta-403 err = %v, want ErrSheetForbidden", err)
	}
	mode = "meta-500"
	if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://api.example.com", sheetID, "dummy-oauth-token"); err == nil {
		t.Fatal("expected error on meta 500")
	}
	mode = "batch-missing-range"
	if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://api.example.com", sheetID, "dummy-oauth-token"); err == nil {
		t.Fatal("expected error when batchGet omits second range")
	}
	mode = "batch-401"
	if _, err := resolveOAuthTabsAndFetch(context.Background(), client, "https://api.example.com", sheetID, "dummy-oauth-token"); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("batch-401 err = %v, want ErrOAuthTokenExpired", err)
	}

	// fetchTabCSVBytes: HTML auth gate with leading BOM + whitespace, text/html content-type, non-200, oversized body.
	bomHTMLClient := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		hdr := make(http.Header)
		hdr.Set("Content-Type", "text/csv")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(strings.NewReader("\xef\xbb\xbf  \n\xef\xbb\xbf<!DOCTYPE html><html>Sign in</html>")),
		}, nil
	})}
	if _, err := fetchTabCSVBytes(nil, bomHTMLClient, "https://sheets.example.com", sheetID, "Questions"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("BOM HTML err = %v, want ErrPublicSheetAuthGate", err)
	}
	tooBigClient := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("a", MaxCSVBytes+1))),
		}, nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), tooBigClient, "https://sheets.example.com", sheetID, "Questions"); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("oversized CSV err = %v, want ErrCSVTooLarge", err)
	}
	notFoundClient := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	if _, err := fetchTabCSVBytes(context.Background(), notFoundClient, "https://sheets.example.com", sheetID, "Questions"); err == nil {
		t.Fatal("expected error for 404 CSV fetch")
	}
}

func TestSheetsHardenR283ParseFlexibleFloatTruncateAndBlockedIPs(t *testing.T) {
	goodFloats := []struct {
		raw  string
		want float64
	}{
		{"1,234.56", 1234.56},
		{"1.234,56", 1234.56},
		{"1\u202f234\u202f567,89", 1234567.89},
		{"1\u00a0000\u00a0000", 1000000},
		{"\u22121,234.5", -1234.5},
		{"+42,5", 42.5},
		{"1,5e2", 150},
		{"1.234.567", 1234567},
	}
	for _, tc := range goodFloats {
		got, err := ParseFlexibleFloat(tc.raw)
		if err != nil || math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want %v", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", "\u00a0", "1_000", "0x10", "NaN", "Inf", "+-1", "-", "1,234,56", strings.Repeat("1", maxFloatInputBytes+1)} {
		if _, err := ParseFlexibleFloat(bad); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) expected error", bad)
		}
	}

	if got := truncateForErr("hello", 0); got != "hello" {
		t.Fatalf("truncateForErr(max=0) = %q", got)
	}
	if got := truncateForErr("café", 4); got != "café" {
		t.Fatalf("truncateForErr(exact) = %q", got)
	}
	if got := truncateForErr("αβγδε", 3); got != "αβγ…" {
		t.Fatalf("truncateForErr(utf8) = %q, want αβγ…", got)
	}

	blockedIPs := []string{
		"0.0.0.0", "::", "100.64.0.1", "169.254.169.254", "192.0.2.1",
		"198.18.0.1", "198.51.100.1", "203.0.113.1", "240.0.0.1",
		"fe80::1", "64:ff9b::1", "100::1", "2001:db8::1", "2002::1", "2001::1",
	}
	if !IsBlockedIP(nil) {
		t.Fatal("IsBlockedIP(nil) must return true")
	}
	for _, s := range blockedIPs {
		ip := net.ParseIP(s)
		if ip == nil || !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%q) expected true", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"} {
		ip := net.ParseIP(s)
		if ip == nil || IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%q) expected false", s)
		}
	}

	if !isBlockedHostname("localhost") || !isBlockedHostname("metadata.google.internal") || isBlockedHostname("example.com") {
		t.Fatal("isBlockedHostname mismatch")
	}
	for _, obf := range []string{"0x7f000001", "0177.0.0.1", "2130706433", "127.1"} {
		if !isObfuscatedNumericHost(obf) {
			t.Errorf("isObfuscatedNumericHost(%q) expected true", obf)
		}
	}
	if isObfuscatedNumericHost("docs.google.com") {
		t.Fatal("docs.google.com must not be flagged as obfuscated numeric host")
	}
}

func TestSheetsHardenR283ParseRowsImageURLSanitizeAndDemoPractice(t *testing.T) {
	if got := sanitizeSheetText("A\u202eB\x07C"); got != "ABC" {
		t.Fatalf("sanitizeSheetText = %q, want ABC", got)
	}
	if err := validateHTTPSURL("javascript:alert(1)", true); err == nil {
		t.Fatal("expected javascript: URL rejected by validateHTTPSURL")
	}
	if err := validateHTTPSURL("http://images.example.com/pic.png", true); err == nil {
		t.Fatal("expected non-HTTPS image URL rejected by validateHTTPSURL")
	}
	if err := validateHTTPSURL("https://user:pass@images.example.com/pic.png", true); err == nil {
		t.Fatal("expected userinfo image URL rejected by validateHTTPSURL")
	}
	if got := NormalizeImageURL(`=IMAGE("https://images.example.com/pic.png")`); got != "https://images.example.com/pic.png" {
		t.Fatalf("expected IMAGE formula unwrapped, got %q", got)
	}

	metaCSV := "title,default_time_sec,scoring_mode,lang\nR283 Quiz,20,speed,en\n"
	qCSV := "question,type,option_a,option_b,option_c,correct_option,correct_answer,image_url\n" +
		"Pick B,mcq,Alpha,Beta,Gamma,B,,https://images.example.com/q.png\n" +
		"Estimate,number,,,,,12.5,\n"
	spec, err := ParseCSV("r283-sheet", strings.NewReader(metaCSV), strings.NewReader(qCSV))
	if err != nil {
		t.Fatalf("ParseCSV unexpected err: %v", err)
	}
	if len(spec.Questions) != 2 || spec.Questions[0].CorrectIndex != 1 {
		t.Fatalf("unexpected parsed questions: %+v", spec.Questions)
	}

	// Demo and practice helpers return isolated copies.
	d1 := DemoQuizForLang("fr")
	d1.Title = "Mutated"
	d2 := DemoQuizForLang("fr")
	if d2.Title == "Mutated" {
		t.Fatal("DemoQuizForLang must return an isolated copy")
	}
	withP := WithPracticeQuestions(spec, 2, "en")
	if len(withP.Questions) != len(spec.Questions)+2 {
		t.Fatalf("WithPracticeQuestions len = %d, want %d", len(withP.Questions), len(spec.Questions)+2)
	}
	if len(PracticeQuestionsForLang("en", 5, true)) != 2 {
		t.Fatal("PracticeQuestionsForLang must cap practice count at 2")
	}
}

func TestSheetsHardenR283ConcurrentOAuthFloatImageAndPracticeRace(t *testing.T) {
	sheetID := "1234567890ABCDEFGHIJ"
	sheetURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"
	metaJSON, _ := json.Marshal(map[string]any{
		"properties": map[string]any{"title": "Concurrent R283"},
		"sheets": []map[string]any{
			{"properties": map[string]any{"title": "Questions"}},
		},
	})
	batchJSON, _ := json.Marshal(map[string]any{
		"valueRanges": []map[string]any{
			{"values": [][]any{{"title"}, {"Concurrent R283"}}},
			{"values": [][]any{
				{"question", "type", "option_a", "option_b", "correct_option"},
				{"Q1", "mcq", "A", "B", "1"},
			}},
		},
	})
	oauthClient := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := string(metaJSON)
		if strings.Contains(r.URL.Path, "values:batchGet") {
			body = string(batchJSON)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	pubClient := &http.Client{Transport: r283RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("sheet") == "Meta" {
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("title\nPub R283\n"))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("question,type,option_a,option_b,correct_option\nQ1,mcq,A,B,1\n"))}, nil
	})}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				if _, err := loadFromURLWithOAuthClient(context.Background(), sheetURL, "dummy-oauth-tok", "https://api.example.com", oauthClient); err != nil {
					t.Errorf("oauth load err: %v", err)
				}
				if _, err := loadFromURLWithClient(context.Background(), sheetURL, "https://sheets.example.com", pubClient); err != nil {
					t.Errorf("public load err: %v", err)
				}
				if v, err := ParseFlexibleFloat("1\u202f234,5"); err != nil || v != 1234.5 {
					t.Errorf("ParseFlexibleFloat = (%v, %v)", v, err)
				}
				_ = NormalizeImageURL("https://images.example.com/item.png")
				_ = truncateForErr("αβγδεζηθ", 4)
				_ = IsBlockedIP(net.ParseIP("93.184.216.34"))
				demo := DemoQuizForLang("en")
				_ = WithPracticeQuestions(demo, 2, "en")
			}
		}()
	}
	wg.Wait()
}
