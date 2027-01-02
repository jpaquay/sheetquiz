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

type r264SheetsRTFunc func(*http.Request) (*http.Response, error)

func (fn r264SheetsRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR264NormalizeImageURLAndExtractSheetIDEdges(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{`"=IMAGE(\"https://example.test/a.png\")"`, `=IMAGE(\"https://example.test/a.png\")`},
		{`<https://storage.googleapis.com/bkt/obj.png?X-Goog-Signature=sig123&X-Goog-Algorithm=GOOG4-RSA-SHA256>`, "https://storage.googleapis.com/bkt/obj.png?X-Goog-Signature=sig123&X-Goog-Algorithm=GOOG4-RSA-SHA256"},
		{"gs://my-bucket/folder/pic.png", "https://storage.googleapis.com/my-bucket/folder/pic.png"},
		{"gs://my-bucket", "gs://my-bucket"},
		{"gs:///obj.png", "gs:///obj.png"},
		{"gs://my-bucket/", "gs://my-bucket/"},
		{"https://storage.cloud.google.com/my-bucket/pic.png?authuser=1&v=2", "https://storage.googleapis.com/my-bucket/pic.png?v=2"},
		{"https://storage.cloud.google.com/my-bucket/pic.png?Signature=abc&authuser=1", "https://storage.cloud.google.com/my-bucket/pic.png?Signature=abc&authuser=1"},
		{"https://drive.google.com/thumbnail?id=ABC123def456&sz=w800&resourcekey=rk1", "https://drive.google.com/thumbnail?id=ABC123def456&resourcekey=rk1&sz=w800"},
		{"http://www.dropbox.com/scl/fi/id1/photo.png?dl=0&rlkey=k1", "https://www.dropbox.com/scl/fi/id1/photo.png?raw=1&rlkey=k1"},
	}
	for _, tc := range cases {
		if got := NormalizeImageURL(tc.raw); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// ExtractSheetID accepts trailing-dot allowed host on default/443 port and rejects control/format runes.
	validID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdef"
	if got, err := ExtractSheetID("https://docs.google.com./spreadsheets/d/" + validID + "/edit#gid=0"); err != nil || got != validID {
		t.Fatalf("trailing dot ExtractSheetID=(%q,%v), want %q", got, err, validID)
	}
	if got, err := ExtractSheetID("https://sheets.google.com:443/spreadsheets/d/" + validID + "/edit"); err != nil || got != validID {
		t.Fatalf("sheets.google.com:443 ExtractSheetID=(%q,%v), want %q", got, err, validID)
	}
	for _, bad := range []string{
		"https://sheets.google.com:8443/spreadsheets/d/" + validID + "/edit",
		"https://user:pass@docs.google.com/spreadsheets/d/" + validID + "/edit",
		validID + "\u200b",
		validID + "\u202e",
		validID + "\U000e0041",
		strings.Repeat("a", MaxURLLength+1),
	} {
		if _, err := ExtractSheetID(bad); err == nil {
			t.Errorf("ExtractSheetID(%q) unexpectedly succeeded", bad)
		}
	}

	if got := truncateForErr("hello", 0); got != "hello" {
		t.Errorf("truncateForErr(maxRunes=0)=%q, want hello", got)
	}
	if got := truncateForErr("éééé", 2); got != "éé…" {
		t.Errorf("truncateForErr(utf8)=%q, want éé…", got)
	}
}

func TestSheetsHardenR264ParseFlexibleFloatPracticeAndOAuthEdges(t *testing.T) {
	t.Parallel()

	okFloats := []struct {
		raw  string
		want float64
	}{
		{"0,123", 0.123},
		{"1,000,000", 1000000},
		{"1.234.567", 1234567},
		{"1.234,56", 1234.56},
		{"1,234.56", 1234.56},
		{"1\u202f234,5", 1234.5},
		{"\u221242,5", -42.5},
		{"+0,5", 0.5},
		{"1,2e3", 1200},
	}
	for _, tc := range okFloats {
		got, err := ParseFlexibleFloat(tc.raw)
		if err != nil || math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("ParseFlexibleFloat(%q) = (%v,%v), want %v", tc.raw, got, err, tc.want)
		}
	}
	for _, bad := range []string{"", " \u00a0 ", "0.000.000", "1,2,3", "1_000", "0x10", "1e999", "NaN", "Inf"} {
		if got, err := ParseFlexibleFloat(bad); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want error", bad, got)
		}
	}

	// PracticeQuestionsForLang and WithPracticeQuestions immutability/clamping.
	if got := PracticeQuestionsForLang("en", 0, false); got != nil {
		t.Fatalf("count=0 want nil, got %d", len(got))
	}
	frOpen := PracticeQuestionsForLang("fr", 5, true)
	if len(frOpen) != 2 || frOpen[1].Type != QuestionTypeNumber {
		t.Fatalf("fr open practice=%+v", frOpen)
	}
	enMCQ := PracticeQuestionsForLang("en", 2, false)
	if len(enMCQ) != 2 || enMCQ[1].Type != QuestionTypeMCQ {
		t.Fatalf("en mcq practice=%+v", enMCQ)
	}
	if WithPracticeQuestions(nil, 2, "en") != nil {
		t.Fatal("WithPracticeQuestions(nil) must return nil")
	}
	base := DemoQuiz()
	origLen := len(base.Questions)
	origFirstIdx := base.Questions[0].Index
	withP := WithPracticeQuestions(base, 2, "")
	if len(base.Questions) != origLen || base.Questions[0].Index != origFirstIdx {
		t.Fatal("WithPracticeQuestions mutated input QuizSpec")
	}
	if len(withP.Questions) != origLen+2 || withP.Questions[0].Index != 0 || withP.Questions[origLen+1].Index != origLen+1 {
		t.Fatalf("unexpected reindexed questions len=%d", len(withP.Questions))
	}

	// Multilingual NormalizeQuizLang and parsePracticeFlag.
	for raw, want := range map[string]string{"fr_BE": "fr", "francais": "fr", "en-GB": "en", "anglais": "en", " ": ""} {
		if got, err := NormalizeQuizLang(raw); err != nil || got != want {
			t.Errorf("NormalizeQuizLang(%q)=(%q,%v), want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizeQuizLang("de"); err == nil {
		t.Error("expected error for unsupported lang 'de'")
	}
	for raw, want := range map[string]bool{"vrai": true, "ja": true, "waar": true, "onwaar": false, "nee": false, "faux": false} {
		if got, err := parsePracticeFlag(raw); err != nil || got != want {
			t.Errorf("parsePracticeFlag(%q)=(%v,%v), want %v", raw, got, err, want)
		}
	}
	if _, err := parsePracticeFlag("maybe"); err == nil {
		t.Error("expected error for invalid practice flag")
	}

	// OAuth client error handling and missing Questions tab fallback resolution.
	validID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdef"
	c401 := &http.Client{Transport: r264SheetsRTFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	if _, err := loadFromURLWithOAuthClient(context.Background(), validID, "tok-r264", "https://sheets.example.test", c401); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("401 err=%v, want ErrOAuthTokenExpired", err)
	}
	c403 := &http.Client{Transport: r264SheetsRTFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	if _, err := loadFromURLWithOAuthClient(context.Background(), validID, "tok-r264", "https://sheets.example.test", c403); !errors.Is(err, ErrSheetForbidden) {
		t.Fatalf("403 err=%v, want ErrSheetForbidden", err)
	}
	metaJSON, _ := json.Marshal(map[string]any{
		"sheets": []map[string]any{{"properties": map[string]any{"title": "Other Tab"}}},
	})
	cNoQ := &http.Client{Transport: r264SheetsRTFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(metaJSON)))}, nil
	})}
	if _, err := resolveOAuthTabsAndFetch(context.Background(), cNoQ, "https://sheets.example.test", validID, "tok-r264"); err == nil {
		t.Fatal("expected error when Questions tab is absent")
	}
}

func TestSheetsHardenR264ConcurrentNormalizeParseAndSafeDialRace(t *testing.T) {
	t.Parallel()

	blockedIPs := []string{
		"::ffff:169.254.169.254",
		"::ffff:100.64.0.1",
		"::ffff:0:192.0.2.1",
		"64:ff9b::192.0.2.1",
		"2002:c000:0201::1",
		"2001:db8::1",
		"198.18.0.1",
	}
	for _, s := range blockedIPs {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Errorf("IsBlockedIP(%s) = false, want true", s)
		}
	}

	validID := "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789abcdef"
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_ = NormalizeImageURL("gs://demo-bucket/assets/q.png")
				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/" + validID + "/edit")
				_, _ = ParseFlexibleFloat("1.234,56")
				_ = sanitizeSheetText("Hi\u200b\u202eWorld")
				_ = WithPracticeQuestions(DemoQuiz(), 1, "fr")
				_, err := safeDialWithDeps(
					context.Background(),
					"tcp",
					"safe.example.test:443",
					func(context.Context, string) ([]net.IPAddr, error) {
						return []net.IPAddr{
							{IP: net.ParseIP("198.51.100.10")},
							{IP: net.ParseIP("100.64.0.5")},
						}, nil
					},
					func(context.Context, string, string) (net.Conn, error) {
						return nil, errors.New("dial must not be called when any resolved IP is blocked")
					},
				)
				if err == nil || !strings.Contains(err.Error(), "blocked destination IP") {
					t.Errorf("safeDialWithDeps err=%v, want blocked destination IP", err)
				}
			}
		}()
	}
	wg.Wait()
}
