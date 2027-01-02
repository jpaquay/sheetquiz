package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSheetsHardenR277ParseFlexibleFloatAndTruncateForErr(t *testing.T) {
	t.Run("narrow NBSP only input and separator edge cases", func(t *testing.T) {
		invalidCases := []string{
			"",
			"\u202f",
			"\u202f \u00a0\u202f",
			"0.123.456",
			"1_000",
			"0x10",
			"NaN",
			"Inf",
			"-Inf",
			"1e999",
			strings.Repeat("1", maxFloatInputBytes+1),
		}
		for _, raw := range invalidCases {
			if got, err := ParseFlexibleFloat(raw); err == nil {
				t.Fatalf("ParseFlexibleFloat(%q) = %v, want error", raw, got)
			}
		}

		validCases := []struct {
			in   string
			want float64
		}{
			{"\u22121\u202f234,50", -1234.5},
			{"0,123", 0.123},
			{"+1,234.5", 1234.5},
			{"-1.234,56", -1234.56},
			{"1.234.567", 1234567},
			{"2\u00a0500,25", 2500.25},
		}
		for _, tc := range validCases {
			got, err := ParseFlexibleFloat(tc.in)
			if err != nil {
				t.Fatalf("ParseFlexibleFloat(%q) unexpected error: %v", tc.in, err)
			}
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("ParseFlexibleFloat(%q) = %v, want %v", tc.in, got, tc.want)
			}
		}
	})

	t.Run("truncateForErr handles multibyte UTF-8 and exact rune boundaries", func(t *testing.T) {
		if got := truncateForErr("hello", 0); got != "hello" {
			t.Fatalf("maxRunes=0: got %q, want hello", got)
		}
		if got := truncateForErr("héllo", 5); got != "héllo" {
			t.Fatalf("exact boundary: got %q, want héllo", got)
		}
		if got := truncateForErr("日本語テスト", 3); got != "日本語…" {
			t.Fatalf("CJK truncation: got %q, want 日本語…", got)
		}
		if got := truncateForErr("abcdef", 3); got != "abc…" {
			t.Fatalf("ASCII truncation: got %q, want abc…", got)
		}
	})
}

func TestSheetsHardenR277ResolveOAuthTabsAndBatchGetErrors(t *testing.T) {
	var (
		metaStatus  atomic.Int32
		batchStatus atomic.Int32
		metaBody    atomic.Value
		batchBody   atomic.Value
		gotRanges   sync.Mutex
		lastRanges  []string
	)
	metaStatus.Store(http.StatusOK)
	batchStatus.Store(http.StatusOK)
	metaBody.Store(`{"sheets":[{"properties":{"title":"META"}},{"properties":{"title":"Quiz's Data!"}}]}`)
	batchBody.Store(`{"valueRanges":[{"values":[["title"],["R277"]]},{"values":[["question","option_a","option_b","correct_option"],["Q1?","Yes","No","A"]]}]}`)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "values:batchGet") {
			gotRanges.Lock()
			lastRanges = append([]string(nil), r.URL.Query()["ranges"]...)
			gotRanges.Unlock()
			w.WriteHeader(int(batchStatus.Load()))
			_, _ = io.WriteString(w, batchBody.Load().(string))
			return
		}
		w.WriteHeader(int(metaStatus.Load()))
		_, _ = io.WriteString(w, metaBody.Load().(string))
	}))
	defer srv.Close()

	// Fallback to first non-meta tab with single quote in name, trailing slash on apiBaseURL.
	spec, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL+"/", "sheet-id-r277", "tok-r277")
	if err != nil {
		t.Fatalf("fallback tab fetch failed: %v", err)
	}
	if spec.Title != "R277" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	gotRanges.Lock()
	rangesCopy := append([]string(nil), lastRanges...)
	gotRanges.Unlock()
	if len(rangesCopy) != 2 || rangesCopy[1] != "'Quiz''s Data!'" {
		t.Fatalf("unexpected quoted ranges: %v", rangesCopy)
	}

	// batchGet 401 -> ErrOAuthTokenExpired
	batchStatus.Store(http.StatusUnauthorized)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("batchGet 401: got %v, want ErrOAuthTokenExpired", err)
	}

	// batchGet 403 -> ErrSheetForbidden
	batchStatus.Store(http.StatusForbidden)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); !errors.Is(err, ErrSheetForbidden) {
		t.Fatalf("batchGet 403: got %v, want ErrSheetForbidden", err)
	}

	// batchGet 500 -> generic API error
	batchStatus.Store(http.StatusInternalServerError)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("batchGet 500: got %v, want status 500 error", err)
	}

	// Missing second valueRange when metaTab != ""
	batchStatus.Store(http.StatusOK)
	batchBody.Store(`{"valueRanges":[{"values":[["title"],["OnlyMeta"]]}]}`)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); err == nil || !strings.Contains(err.Error(), "missing Meta or Questions range") {
		t.Fatalf("missing range: got %v", err)
	}

	// No non-meta tab available
	metaBody.Store(`{"sheets":[{"properties":{"title":"Meta"}}]}`)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); err == nil || !strings.Contains(err.Error(), "Questions") {
		t.Fatalf("no questions tab: got %v", err)
	}

	// Invalid JSON from batchGet
	metaBody.Store(`{"sheets":[{"properties":{"title":"Question"}}]}`)
	batchBody.Store(`{not-json`)
	if _, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277"); err == nil {
		t.Fatal("invalid batchGet JSON must fail")
	}

	// Singular "Question" tab works cleanly.
	b, _ := json.Marshal(map[string]any{
		"valueRanges": []map[string]any{
			{"values": [][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "OptA", "OptB", "A"}}},
		},
	})
	batchBody.Store(string(b))
	spec2, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-id-r277", "tok-r277")
	if err != nil || len(spec2.Questions) != 1 {
		t.Fatalf("singular Question tab failed: spec=%+v err=%v", spec2, err)
	}
}

func TestSheetsHardenR277BlockedIPSanitizeTextAndPracticeQuestions(t *testing.T) {
	t.Run("IsBlockedIP covers IPv6 transition and documentation ranges", func(t *testing.T) {
		blocked := []string{
			"::ffff:127.0.0.1",
			"::ffff:169.254.169.254",
			"::ffff:0:127.0.0.1",
			"64:ff9b::1",
			"2002::1",
			"2001::1",
			"2001:db8::1",
			"192.0.2.1",
			"198.51.100.1",
			"203.0.113.1",
			"100.64.0.1",
		}
		if !IsBlockedIP(nil) {
			t.Fatal("nil IP must be blocked")
		}
		for _, s := range blocked {
			ip := net.ParseIP(s)
			if ip == nil {
				t.Fatalf("failed to parse IP %q", s)
			}
			if !IsBlockedIP(ip) {
				t.Fatalf("expected IP %s to be blocked", s)
			}
		}
		if IsBlockedIP(net.ParseIP("1.0.0.1")) {
			t.Fatal("public IP 1.0.0.1 must not be blocked")
		}
	})

	t.Run("sanitizeSheetText strips invalid raw bytes but preserves literal U+FFFD", func(t *testing.T) {
		// Invalid raw UTF-8 byte 0xff is stripped; valid U+FFFD (3-byte sequence) is preserved.
		gotInvalid := sanitizeSheetText("ab\xffcd")
		if gotInvalid != "abcd" {
			t.Fatalf("raw 0xff: got %q, want abcd", gotInvalid)
		}
		gotValidRep := sanitizeSheetText("ab\ufffdcd")
		if gotValidRep != "ab\ufffdcd" {
			t.Fatalf("literal U+FFFD: got %q, want ab\ufffdcd", gotValidRep)
		}
		gotBidi := sanitizeSheetText("hello\u202eworld\u200b")
		if gotBidi != "helloworld" {
			t.Fatalf("bidi/zwsp: got %q, want helloworld", gotBidi)
		}
	})

	t.Run("isObfuscatedNumericHost and PracticeQuestionsForLang", func(t *testing.T) {
		for _, host := range []string{"2130706433", "0x7f000001", "0177.0.0.1", "127.1", "2130706433."} {
			if !isObfuscatedNumericHost(host) {
				t.Fatalf("expected %q to be detected as obfuscated numeric host", host)
			}
		}
		for _, host := range []string{"", "example.invalid", "127.example.invalid"} {
			if isObfuscatedNumericHost(host) {
				t.Fatalf("expected %q not to be obfuscated numeric host", host)
			}
		}

		if got := PracticeQuestionsForLang("en", 0, true); len(got) != 0 {
			t.Fatalf("count=0: got %d, want 0", len(got))
		}
		fr := PracticeQuestionsForLang(" FR ", 5, true)
		if len(fr) != 2 || !fr[0].Practice || !fr[1].Practice || fr[1].Type != QuestionTypeNumber {
			t.Fatalf("FR clamped practice with open questions: %+v", fr)
		}
		enNoOpen := PracticeQuestionsForLang("en", 2, false)
		if len(enNoOpen) != 2 || enNoOpen[1].Type != QuestionTypeMCQ {
			t.Fatalf("EN practice without open questions: %+v", enNoOpen)
		}
		if WithPracticeQuestions(nil, 2, "en") != nil {
			t.Fatal("WithPracticeQuestions(nil) must return nil")
		}
		base := DemoQuiz()
		origLen := len(base.Questions)
		extended := WithPracticeQuestions(base, 2, "en")
		if len(base.Questions) != origLen {
			t.Fatal("WithPracticeQuestions must not mutate caller spec")
		}
		if len(extended.Questions) != origLen+2 {
			t.Fatalf("got %d questions, want %d", len(extended.Questions), origLen+2)
		}
	})
}

func TestSheetsHardenR277ConcurrentParseSanitizeAndOAuthRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "values:batchGet") {
			if r.URL.Query().Get("ranges") == "Meta" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"bad range"}`)
				return
			}
			_, _ = io.WriteString(w, `{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],["Q?","A","B","A"]]}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"sheets":[{"properties":{"title":"Quiz Tab"}}]}`)
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = ParseFlexibleFloat("\u22121\u202f234,50")
				_, _ = ParseFlexibleFloat("\u202f")
				_ = truncateForErr("日本語テスト", 3)
				_ = sanitizeSheetText("a\xffb\u202ec")
				_ = NormalizeImageURL(`=IMAGE("https://storage.googleapis.com/bucket/pic.png")`)
				_, _ = ParseRows("sheet-race",
					[][]string{{"title", "lang"}, {"Race Quiz", "en"}},
					[][]string{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "A"}},
				)
				spec, err := loadFromURLWithOAuthClient(
					context.Background(),
					"https://docs.google.com/spreadsheets/d/1234567890abcdef/edit",
					"tok-race",
					srv.URL,
					srv.Client(),
				)
				if err != nil || len(spec.Questions) != 1 {
					t.Errorf("concurrent loadFromURLWithOAuthClient failed: spec=%+v err=%v", spec, err)
				}
			}
		}()
	}
	wg.Wait()
}
