package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type r241RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r241RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestLoaderR241EffectiveURLPortAndParseFloatEdges(t *testing.T) {
	// effectiveURLPort covers nil URL, explicit port, default http/https, and unknown scheme.
	if got := effectiveURLPort(nil); got != "" {
		t.Errorf("effectiveURLPort(nil) = %q, want empty", got)
	}
	portCases := []struct {
		raw  string
		want string
	}{
		{"https://sheets.example.com/path", "443"},
		{"http://sheets.example.com/path", "80"},
		{"https://sheets.example.com:8443/path", "8443"},
		{"ftp://sheets.example.com/file", ""},
	}
	for _, tc := range portCases {
		u, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", tc.raw, err)
		}
		if got := effectiveURLPort(u); got != tc.want {
			t.Errorf("effectiveURLPort(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	// ParseFlexibleFloat edge cases: whitespace-only after NBSP/narrow-NBSP stripping,
	// leading-zero decimal comma, multi-dot thousands, invalid grouping, overflow, underscores, hex floats.
	floatValid := []struct {
		in   string
		want float64
	}{
		{"0,123", 0.123},
		{"+1.234.567", 1234567},
		{"-1\u00a0234,5", -1234.5},
		{"3\u202f000", 3000},
		{"-0,0", 0},
	}
	for _, tc := range floatValid {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}
	floatInvalid := []string{
		"",
		" \u00a0\u202f ",
		"1_000",
		"0x1p2",
		"NaN",
		"Inf",
		"1e309",
		strings.Repeat("9", maxFloatInputBytes+1),
	}
	for _, in := range floatInvalid {
		if got, err := ParseFlexibleFloat(in); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want error", in, got)
		}
	}
}

func TestLoaderR241ParseRowsSparseMCQNegativeZeroAndJSONRedaction(t *testing.T) {
	meta := [][]string{
		{"title", "scoring_mode", "lang", "title"},
		{"R241 Primary Title", "vitesse", "fr-CA", "Duplicate Ignored"},
	}
	questions := [][]string{
		{"type", "question", "option_a", "option_b", "option_c", "option_d", "correct_option", "correct_answer", "tolerance", "practice", "explanation"},
		// Sparse MCQ: A and C present, B and D empty -> "Choice C." must map to index 1.
		{"qcm", "Sparse MCQ R241?", "Alpha", "", "Gamma", "", "Choice C.", "", "", "oui", "secret-exp-1"},
		// Numeric question with -0.0 tolerance normalized to +0.0 and empty pipe segments skipped.
		{"nombre", "Number R241?", "", "", "", "", "", " | 42 | 42,0 | ", "-0.0", "non", "secret-exp-2"},
		// Blank prompt row skipped silently.
		{"", "   ", "", "", "", "", "", "", "", "", ""},
		// Aliased short_text question.
		{"short_text", "Open R241?", "", "", "", "", "", "dummy-ans-a|dummy-ans-b", "", "faux", "secret-exp-3"},
	}

	spec, err := ParseRows("sheet-r241-sparse-0001", meta, questions)
	if err != nil {
		t.Fatalf("ParseRows failed: %v", err)
	}
	if spec.Title != "R241 Primary Title" {
		t.Errorf("Title = %q, want duplicate header ignored", spec.Title)
	}
	if spec.ScoringMode != "speed" || spec.Lang != "fr" {
		t.Errorf("ScoringMode=%q Lang=%q, want speed/fr", spec.ScoringMode, spec.Lang)
	}
	if len(spec.Questions) != 3 {
		t.Fatalf("got %d questions, want 3", len(spec.Questions))
	}

	mcq := spec.Questions[0]
	if mcq.CorrectIndex != 1 || !mcq.Practice || len(mcq.Options) != 2 {
		t.Errorf("sparse MCQ mismatch: %+v", mcq)
	}
	num := spec.Questions[1]
	if num.Type != QuestionTypeNumber || num.Tolerance != 0 || math.Signbit(num.Tolerance) {
		t.Errorf("tolerance not normalized to +0.0: %v (signbit=%v)", num.Tolerance, math.Signbit(num.Tolerance))
	}
	if len(num.AcceptedAnswers) != 2 || num.CorrectAnswer != "42" {
		t.Errorf("unexpected accepted answers: %+v", num.AcceptedAnswers)
	}

	// Verify answer keys and explanations never serialize to player-facing JSON.
	for _, q := range spec.Questions {
		raw, err := json.Marshal(q)
		if err != nil {
			t.Fatalf("json.Marshal question %d: %v", q.Index, err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("json.Unmarshal question %d: %v", q.Index, err)
		}
		for _, forbidden := range []string{"correct_index", "CorrectIndex", "accepted_answers", "AcceptedAnswers", "correct_answer", "CorrectAnswer", "explanation", "Explanation"} {
			if _, exists := m[forbidden]; exists {
				t.Errorf("question %d leaked field %q in JSON: %s", q.Index, forbidden, string(raw))
			}
		}
	}

	// Sparse MCQ must reject "B" when option_b is empty.
	badOpts := []indexedOpt{{letter: 'A', text: "Alpha"}, {letter: 'C', text: "Gamma"}}
	if got := resolveMCQCorrectIndex("Option B)", badOpts); got != -1 {
		t.Errorf("resolveMCQCorrectIndex(Option B) with sparse opts = %d, want -1", got)
	}
	if got := resolveMCQCorrectIndex("2", badOpts); got != 1 {
		t.Errorf("resolveMCQCorrectIndex(2) with sparse opts = %d, want 1", got)
	}
	if got := resolveMCQCorrectIndex("choix a:", badOpts); got != 0 {
		t.Errorf("resolveMCQCorrectIndex(choix a:) = %d, want 0", got)
	}
}

func TestLoaderR241OAuthFallbackAndBOMAuthGate(t *testing.T) {
	const sheetID = "AbCdEfGhIjKlMnOpQrStUv12"
	const dummyTok = "r241-dummy-bearer-token"

	// 1. Generic 400 falls back to resolveOAuthTabsAndFetch with apostrophe tab name and no Meta tab.
	var mu sync.Mutex
	var seenRanges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v4/spreadsheets/"+sheetID+"/values:batchGet" && len(r.URL.Query()["ranges"]) == 2 && r.URL.Query()["ranges"][0] == "Meta":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unable to parse range: Meta"}}`))
		case r.URL.Path == "/v4/spreadsheets/"+sheetID:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{"title": "Fallback R241 Title"},
				"sheets": []map[string]any{
					{"properties": map[string]any{"title": "  "}},
					{"properties": map[string]any{"title": "Quiz's Sheet"}},
				},
			})
		case r.URL.Path == "/v4/spreadsheets/"+sheetID+"/values:batchGet":
			mu.Lock()
			seenRanges = append([]string(nil), r.URL.Query()["ranges"]...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"valueRanges": []map[string]any{
					{
						"values": [][]any{
							{"question", "option_a", "option_b", "correct_option"},
							{"R241 Fallback?", "One", "Two", "A"},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec, err := loadFromURLWithOAuthClient(context.Background(), sheetID, dummyTok, srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("loadFromURLWithOAuthClient fallback failed: %v", err)
	}
	if spec.Title != "Fallback R241 Title" || len(spec.Questions) != 1 {
		t.Errorf("unexpected fallback spec: %+v", spec)
	}
	mu.Lock()
	if len(seenRanges) != 1 || seenRanges[0] != "'Quiz''s Sheet'" {
		t.Errorf("unexpected quoted ranges: %v", seenRanges)
	}
	mu.Unlock()

	// 2. HTTP 400 with FAILED_PRECONDITION reports non-native spreadsheet error.
	precondSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION"}}`))
	}))
	defer precondSrv.Close()
	if _, err := loadFromURLWithOAuthClient(context.Background(), sheetID, dummyTok, precondSrv.URL, precondSrv.Client()); err == nil || !strings.Contains(err.Error(), "not a native Google Sheet") {
		t.Errorf("expected non-native sheet error, got %v", err)
	}

	// 3. BOM-prefixed HTML auth gate in fetchTabCSVBytes with nil ctx.
	htmlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte("\xef\xbb\xbf  \n <!DOCTYPE HTML><html>signin</html>"))
	}))
	defer htmlSrv.Close()
	//nolint:staticcheck // intentionally exercising nil ctx fallback guard
	if _, err := fetchTabCSVBytes(nil, htmlSrv.Client(), htmlSrv.URL, sheetID, "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Errorf("expected ErrPublicSheetAuthGate, got %v", err)
	}

	// 4. resolveOAuthTabsAndFetch with nil ctx and missing Questions tab returns specific error.
	emptyMetaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"properties": map[string]any{"title": "Empty"},
			"sheets":     []map[string]any{},
		})
	}))
	defer emptyMetaSrv.Close()
	//nolint:staticcheck // intentionally exercising nil ctx fallback guard
	if _, err := resolveOAuthTabsAndFetch(nil, emptyMetaSrv.Client(), emptyMetaSrv.URL, sheetID, dummyTok); err == nil {
		t.Error("expected error when spreadsheet has no tabs")
	}
}

func TestLoaderR241SafeDialRedirectsAndImageURLs(t *testing.T) {
	// IsBlockedIP checks on non-LAN reserved/documentation/NAT64/SIIT ranges.
	blocked := []string{
		"127.0.0.1",
		"100.64.0.1",
		"192.0.2.1",
		"198.18.0.1",
		"198.51.100.1",
		"203.0.113.1",
		"240.0.0.1",
		"64:ff9b::127.0.0.1",
		"64:ff9b:1::1",
		"::ffff:0:192.0.2.1",
		"100::1",
		"2001:db8::1",
		"2002:cb00:7101::1",
		"2001::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil || !IsBlockedIP(ip) {
			t.Errorf("expected IsBlockedIP(%s) == true", s)
		}
	}

	// safeDialWithDeps: reject entire set if any resolved IP is blocked (no dial attempted).
	dialCalled := false
	_, err := safeDialWithDeps(
		context.Background(),
		"tcp",
		"dual.example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("203.0.113.10")},
			}, nil
		},
		func(context.Context, string, string) (net.Conn, error) {
			dialCalled = true
			return nil, errors.New("should not dial")
		},
	)
	if err == nil || dialCalled {
		t.Errorf("expected mixed safe+blocked resolution rejected without dialing (err=%v, dialCalled=%v)", err, dialCalled)
	}

	// safeDialWithDeps: fallback across multiple safe public IPs on dial failure.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	var attempts []string
	conn, err := safeDialWithDeps(
		nil, //nolint:staticcheck // intentionally exercising nil ctx guard
		"tcp",
		"fallback.example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("93.184.216.35")},
			}, nil
		},
		func(_ context.Context, _ string, target string) (net.Conn, error) {
			attempts = append(attempts, target)
			if len(attempts) == 1 {
				return nil, errors.New("dial failed")
			}
			return c1, nil
		},
	)
	if err != nil || conn != c1 || len(attempts) != 2 {
		t.Errorf("expected fallback dial success on 2nd IP: conn=%v err=%v attempts=%v", conn, err, attempts)
	}

	// NewSafeHTTPClient strips sensitive headers across port change on same host.
	client := NewSafeHTTPClient(5 * time.Second)
	origReq, _ := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	crossPortReq, _ := http.NewRequest(http.MethodGet, "https://example.com:8443/next", nil)
	crossPortReq.Header.Set("Authorization", "Bearer r241-dummy")
	crossPortReq.Header.Set("Proxy-Authorization", "Basic r241-dummy")
	crossPortReq.Header.Set("Cookie", "sid=r241-dummy")
	if err := client.CheckRedirect(crossPortReq, []*http.Request{origReq}); err != nil {
		t.Fatalf("unexpected redirect error: %v", err)
	}
	for _, hdr := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
		if got := crossPortReq.Header.Get(hdr); got != "" {
			t.Errorf("expected %s stripped on cross-port redirect, got %q", hdr, got)
		}
	}

	// newSafeOAuthHTTPClient blocks redirect off sheets.googleapis.com:443.
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	oauthAltPort, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com:8443/v4/x", nil)
	if err := oauthClient.CheckRedirect(oauthAltPort, []*http.Request{origReq}); err == nil {
		t.Error("expected OAuth redirect to non-443 port blocked")
	}

	// NormalizeImageURL preserves signed storage.cloud.google.com and rewrites =IMAGE('...').
	signed := "https://storage.cloud.google.com/bucket/img.png?X-Goog-Signature=dummy-sig&authuser=0"
	if got := NormalizeImageURL(signed); got != signed {
		t.Errorf("signed cloud console URL mutated: %q", got)
	}
	wrapped := `=IMAGE('gs://my-bucket/path/pic.png', 1)`
	if got := NormalizeImageURL(wrapped); got != "https://storage.googleapis.com/my-bucket/path/pic.png" {
		t.Errorf("NormalizeImageURL(%q) = %q", wrapped, got)
	}

	// sanitizeSheetText preserves ZWJ/ZWNJ while stripping Unicode Tags and invalid UTF-8.
	raw := "A\u200dB\u200cC\U000e0001\xffD\tE"
	got := sanitizeSheetText(raw)
	if got != "A\u200dB\u200cCD\tE" {
		t.Errorf("sanitizeSheetText = %q", got)
	}

	// Dummy round-trip test for truncateForErr boundary with multibyte runes.
	if tr := truncateForErr("αβγδε", 3); tr != "αβγ…" {
		t.Errorf("truncateForErr = %q, want αβγ…", tr)
	}
	if tr := truncateForErr("αβγ", 3); tr != "αβγ" {
		t.Errorf("truncateForErr exact = %q, want αβγ", tr)
	}
}

func TestLoaderR241ConcurrentRaceStress(t *testing.T) {
	// Ensure no races across ParseRows, NormalizeImageURL, effectiveURLPort,
	// sanitizeSheetText, and mock OAuth client calls.
	const sheetID = "ZxCvBnMaSdFgHjKlQwErTy12"
	oauthClient := &http.Client{
		Transport: r241RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			_ = json.NewEncoder(rec).Encode(map[string]any{
				"valueRanges": []map[string]any{
					{"values": [][]any{{"title"}, {"Race R241"}}},
					{"values": [][]any{{"question", "option_a", "option_b", "correct_option"}, {"Q?", "A", "B", "B"}}},
				},
			})
			res := rec.Result()
			res.Request = r
			return res, nil
		}),
	}

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			spec, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "r241-tok-dummy", "https://sheets.example.test", oauthClient)
			if err != nil || spec == nil || len(spec.Questions) != 1 {
				t.Errorf("worker %d OAuth load failed: spec=%v err=%v", id, spec, err)
			}
			_ = WithPracticeQuestions(spec, 2, "fr")
			_ = NormalizeImageURL(fmt.Sprintf("https://drive.google.com/file/u/0/d/fileid12345_%02d/view?resourcekey=rk1", id))
			u, _ := url.Parse("https://example.test:9443/x")
			_ = effectiveURLPort(u)
			_ = sanitizeSheetText("val\u202e\U000e0041ok")
			_, _ = ParseFlexibleFloat("0,125")
		}(i)
	}
	wg.Wait()
}
