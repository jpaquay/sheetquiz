package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type r281RoundTripFunc func(*http.Request) (*http.Response, error)

func (fn r281RoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR281ExtractIDBoundsAndOAuthTabEdgeCases(t *testing.T) {
	validID := "1234567890ABCDEFGHIJ"
	goodURLs := []string{
		"https://docs.google.com/spreadsheets/u/3/d/" + validID + "/edit#gid=0",
		"https://sheets.google.com/spreadsheets/d/" + validID + "/",
		"https://docs.google.com.:443/spreadsheets/d/" + validID + "/edit",
		validID,
		strings.Repeat("a", maxSheetIDLen),
	}
	for _, raw := range goodURLs {
		got, err := ExtractSheetID(raw)
		if err != nil {
			t.Fatalf("ExtractSheetID(%q) unexpected err: %v", raw, err)
		}
		if len(got) < 20 {
			t.Fatalf("ExtractSheetID(%q) returned short id %q", raw, got)
		}
	}

	badURLs := []string{
		"",
		"http://docs.google.com/spreadsheets/d/" + validID + "/edit",
		"https://user:pass@docs.google.com/spreadsheets/d/" + validID + "/edit",
		"https://docs.google.com:8443/spreadsheets/d/" + validID + "/edit",
		"https://docs.google.com/spreadsheets/d/" + validID + "\u200b/edit",
		"https://docs.google.com/spreadsheets/d/" + validID + "\n/edit",
		strings.Repeat("b", 19),
		strings.Repeat("b", maxSheetIDLen+1),
		"https://docs.google.com/spreadsheets/d/" + validID + "/" + strings.Repeat("x", MaxURLLength),
	}
	for _, raw := range badURLs {
		if got, err := ExtractSheetID(raw); err == nil {
			t.Fatalf("ExtractSheetID(%q) expected error, got %q", raw, got)
		}
	}

	// Invalid bearer token returns ErrOAuthTokenExpired without hitting network.
	var calls int
	noNetClient := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("should not be called")
		}),
	}
	for _, badTok := range []string{"", "tok with space", "tok\nline", "tok\u00e9"} {
		if _, err := loadFromURLWithOAuthClient(context.Background(), validID, badTok, "https://api.example.invalid", noNetClient); !errors.Is(err, ErrOAuthTokenExpired) {
			t.Fatalf("bad token %q: got %v, want ErrOAuthTokenExpired", badTok, err)
		}
	}
	if calls != 0 {
		t.Fatalf("expected 0 network calls for bad tokens, got %d", calls)
	}

	// 400 failed_precondition returns native-sheet error without falling back to metadata.
	metaHit := false
	precondClient := &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.RawQuery, "fields=") {
				metaHit = true
			}
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"status":"FAILED_PRECONDITION","message":"This operation is not supported for this document"}}`)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	if _, err := loadFromURLWithOAuthClient(context.Background(), validID, "valid-token", "https://api.example.invalid", precondClient); err == nil || !strings.Contains(err.Error(), "native Google Sheet") {
		t.Fatalf("expected native Google Sheet error, got %v", err)
	}
	if metaHit {
		t.Fatal("metadata fallback must not run for FAILED_PRECONDITION")
	}

	// 400 fallback with no Meta tab, quoted single-quote tab name, and typed JSON cells.
	var capturedRange string
	fallbackClient := &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.Contains(r.URL.RawQuery, "ranges=Meta"):
				return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unable to parse range"}}`)), Header: make(http.Header)}, nil
			case strings.Contains(r.URL.RawQuery, "fields="):
				body := `{"properties":{"title":"Quoted Title"},"sheets":[{"properties":{"title":"Quiz's Q&A"}}]}`
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			default:
				capturedRange = r.URL.Query().Get("ranges")
				resp := map[string]any{
					"valueRanges": []map[string]any{
						{
							"values": [][]any{
								{"question", "type", "correct_answer", "tolerance", "practice"},
								{"Pi approx?", "number", 3.14, 0.05, true},
								{"Ignored nil?", "text", "ok", nil, false},
							},
						},
					},
				}
				b, _ := json.Marshal(resp)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
			}
		}),
	}
	spec, err := loadFromURLWithOAuthClient(context.Background(), validID, "valid-token", "https://api.example.invalid", fallbackClient)
	if err != nil {
		t.Fatalf("fallback OAuth load failed: %v", err)
	}
	if capturedRange != "'Quiz''s Q&A'" {
		t.Fatalf("unexpected quoted range: %q", capturedRange)
	}
	if spec.Title != "Quoted Title" || len(spec.Questions) != 2 || !spec.Questions[0].Practice || spec.Questions[0].CorrectAnswer != "3.14" {
		t.Fatalf("unexpected fallback spec: %+v", spec)
	}

	// Fallback where metadata returns only empty sheet titles fails cleanly.
	emptyMetaClient := &http.Client{
		Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if strings.Contains(r.URL.RawQuery, "fields=") {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"sheets":[{"properties":{"title":"   "}}]}`)), Header: make(http.Header)}, nil
			}
			return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
		}),
	}
	if _, err := loadFromURLWithOAuthClient(context.Background(), validID, "valid-token", "https://api.example.invalid", emptyMetaClient); err == nil {
		t.Fatal("expected error when no non-empty Questions tab exists")
	}

	// Fallback batchGet returning 401/403/500 and oversized row bytes.
	for _, tc := range []struct {
		code    int
		wantErr error
	}{
		{http.StatusUnauthorized, ErrOAuthTokenExpired},
		{http.StatusForbidden, ErrSheetForbidden},
		{http.StatusInternalServerError, nil},
	} {
		cl := &http.Client{
			Transport: r281RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.Contains(r.URL.RawQuery, "ranges=Meta") {
					return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
				}
				if strings.Contains(r.URL.RawQuery, "fields=") {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"sheets":[{"properties":{"title":"Questions"}}]}`)), Header: make(http.Header)}, nil
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(`{}`)), Header: make(http.Header)}, nil
			}),
		}
		_, err := loadFromURLWithOAuthClient(context.Background(), validID, "valid-token", "https://api.example.invalid", cl)
		if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
			t.Fatalf("batchGet status %d: got %v, want %v", tc.code, err, tc.wantErr)
		}
	}

	// anyMatrixToStringsBounded rejects rows exceeding maxCSVRowBytes.
	if _, err := anyMatrixToStringsBounded([][]any{{strings.Repeat("a", maxCSVRowBytes+1)}}, maxCSVRowBytes); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}
	if err := checkMatrixBounds(make([][]string, maxMetaCSVRows+1), maxMetaCSVRows, maxCSVColumns); !errors.Is(err, ErrTooManyCSVRows) {
		t.Fatalf("expected ErrTooManyCSVRows, got %v", err)
	}
}

func TestSheetsHardenR281ParseRowsHeaderAliasesAndImageNormalization(t *testing.T) {
	metaRows := [][]string{
		{"title", "scoring_mode", "language"},
		{"R281 Meta", "vitesse", "français"},
	}
	qRows := [][]string{
		{"question", "type", "option_b", "option_d", "correct_option", "correct_answer", "tolerance", "points_multiplier", "essai"},
		{"Sparse MCQ", "qcm", "Alpha", "Delta", "option D.", "", "", "10", "oui"},
		{"Text Match", "qcm", "First Opt", "Second Opt", "option Second Opt", "", "", "2.5", "vrai"},
		{"Num NegZero", "nombre", "", "", "", "42", "-0.0", "1", "non"},
	}
	spec, err := ParseRows("sheet-r281", metaRows, qRows)
	if err != nil {
		t.Fatalf("ParseRows failed: %v", err)
	}
	if spec.ScoringMode != "speed" || spec.Lang != "fr" {
		t.Fatalf("unexpected meta: mode=%q lang=%q", spec.ScoringMode, spec.Lang)
	}
	if spec.Questions[0].CorrectIndex != 1 || !spec.Questions[0].Practice || spec.Questions[0].PointsMultiplier != 10 {
		t.Fatalf("unexpected Q0: %+v", spec.Questions[0])
	}
	if spec.Questions[1].CorrectIndex != 1 || !spec.Questions[1].Practice {
		t.Fatalf("unexpected Q1: %+v", spec.Questions[1])
	}
	if math.Signbit(spec.Questions[2].Tolerance) || spec.Questions[2].Practice {
		t.Fatalf("expected +0.0 tolerance and practice=false on Q2, got %+v", spec.Questions[2])
	}

	// Open text TODO prefix rejected.
	_, err = ParseRows("sheet-r281", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Unfinished", "texte", "todo: fill in"},
	})
	if err == nil || !strings.Contains(err.Error(), "missing correct_answer") {
		t.Fatalf("expected TODO rejection, got %v", err)
	}

	// Alias limit: 20 allowed (with empty segments skipped), 21 rejected.
	aliases20 := strings.Join(makeSliceRange("a", 20), "||")
	if _, err := ParseRows("sheet-r281", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Twenty", "text", "|" + aliases20 + "|"},
	}); err != nil {
		t.Fatalf("expected 20 aliases accepted, got %v", err)
	}
	aliases21 := strings.Join(makeSliceRange("a", 21), "|")
	if _, err := ParseRows("sheet-r281", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"TwentyOne", "text", aliases21},
	}); err == nil || !strings.Contains(err.Error(), "maximum of 20 aliases") {
		t.Fatalf("expected 21 aliases rejected, got %v", err)
	}

	// Invalid points_multiplier values.
	for _, badMult := range []string{"0", "-1", "10.1", "NaN", "Inf"} {
		_, err := ParseRows("sheet-r281", nil, [][]string{
			{"question", "type", "correct_answer", "points_multiplier"},
			{"Mult", "text", "ok", badMult},
		})
		if err == nil {
			t.Fatalf("expected error for points_multiplier %q", badMult)
		}
	}

	// truncateForErr UTF-8 rune safety and non-positive limit.
	if got := truncateForErr("héllo", 0); got != "héllo" {
		t.Fatalf("maxRunes=0 changed string: %q", got)
	}
	if got := truncateForErr("éééé", 2); got != "éé…" {
		t.Fatalf("truncateForErr UTF-8 got %q, want %q", got, "éé…")
	}

	// NormalizeImageURL cases.
	signedGCS := "https://storage.googleapis.com/my-bucket/img.png?X-Goog-Signature=deadbeef&X-Goog-Expires=60"
	if got := NormalizeImageURL(signedGCS); got != signedGCS {
		t.Fatalf("signed GCS URL altered: %q", got)
	}
	if got := NormalizeImageURL("gs://my-bucket/path/img.png"); got != "https://storage.googleapis.com/my-bucket/path/img.png" {
		t.Fatalf("gs:// rewrite got %q", got)
	}
	if got := NormalizeImageURL("gs://my-bucket/"); got != "gs://my-bucket/" {
		t.Fatalf("empty gs object altered: %q", got)
	}
	if got := NormalizeImageURL("https://storage.cloud.google.com/b/o.png?authuser=1&alt=media"); got != "https://storage.googleapis.com/b/o.png?alt=media" {
		t.Fatalf("storage.cloud.google.com rewrite got %q", got)
	}
	if got := NormalizeImageURL("=IMAGE('https://www.dropbox.com/scl/fi/abc123/pic.png?dl=0&rlkey=xyz', 2)"); got != "https://www.dropbox.com/scl/fi/abc123/pic.png?raw=1&rlkey=xyz" {
		t.Fatalf("dropbox formula rewrite got %q", got)
	}
	gotDrive := NormalizeImageURL("https://drive.google.com/file/u/1/d/AbCdEfGhIj12/view?resourcekey=rk-1")
	if !strings.HasPrefix(gotDrive, "https://drive.google.com/thumbnail?") || !strings.Contains(gotDrive, "id=AbCdEfGhIj12") || !strings.Contains(gotDrive, "resourcekey=rk-1") {
		t.Fatalf("drive rewrite got %q", gotDrive)
	}
}

func makeSliceRange(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s%d", prefix, i)
	}
	return out
}

func TestSheetsHardenR281SafeDialRedirectHeadersAndCSVGuards(t *testing.T) {
	// IsBlockedIP matrix including IPv6 special-use and SIIT.
	blocked := []string{
		"127.0.0.1", net.IPv4(10, 0, 0, 1).String(), "169.254.169.254", "100.64.0.1",
		"0.1.2.3", "192.0.0.1", "192.0.2.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "240.0.0.1",
		"fc00::1", "fec0::1", "64:ff9b::1", "64:ff9b:1::1", "100::1", "2001:db8::1", "2001:2::1", "2002::1", "2001::1",
		"::ffff:0:127.0.0.1",
	}
	for _, s := range blocked {
		if !IsBlockedIP(net.ParseIP(s)) {
			t.Fatalf("expected IP %s to be blocked", s)
		}
	}
	if !IsBlockedIP(nil) {
		t.Fatal("expected nil IP to be blocked")
	}
	if IsBlockedIP(net.ParseIP("93.184.216.34")) {
		t.Fatal("expected public documentation-free IP to be allowed")
	}

	// safeDialWithDeps: mixed safe+blocked fails closed before dialing.
	dialCalled := false
	lookupMixed := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{
			{IP: net.ParseIP("93.184.216.34")},
			{IP: net.ParseIP("127.0.0.1")},
		}, nil
	}
	dialStub := func(context.Context, string, string) (net.Conn, error) {
		dialCalled = true
		return nil, errors.New("should not dial")
	}
	if _, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443", lookupMixed, dialStub); err == nil {
		t.Fatal("expected mixed IP resolution to fail closed")
	}
	if dialCalled {
		t.Fatal("dialer must not be called when any resolved IP is blocked")
	}

	// safeDialWithDeps: fallback to second safe IP when first fails.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	var attempts []string
	gotConn, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("93.184.216.34")},
				{IP: net.ParseIP("93.184.216.35")},
			}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			attempts = append(attempts, addr)
			if len(attempts) == 1 {
				return nil, errors.New("first refused")
			}
			return c1, nil
		},
	)
	if err != nil || gotConn != c1 || len(attempts) != 2 {
		t.Fatalf("expected fallback to second safe IP: err=%v attempts=%v", err, attempts)
	}

	// Zone ID, blocked hostnames, empty DNS, cancelled context.
	for _, addr := range []string{"[fe80::1%eth0]:443", "svc.internal:443", "api.svc:443", "metadata.goog.:443"} {
		if _, err := safeDialWithDeps(context.Background(), "tcp", addr, lookupMixed, dialStub); err == nil {
			t.Fatalf("expected blocked addr %q", addr)
		}
	}
	if _, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) { return nil, nil }, dialStub); err == nil {
		t.Fatal("expected empty DNS error")
	}
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := safeDialWithDeps(cancelCtx, "tcp", "example.com:443", lookupMixed, dialStub); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// NewSafeHTTPClient CheckRedirect strips auth headers across port change and enforces 5-redirect cap.
	safeClient := NewSafeHTTPClient(time.Second)
	uOrig, _ := url.Parse("https://example.com:443/a")
	uPort, _ := url.Parse("https://example.com:8443/b")
	req := &http.Request{URL: uPort, Header: http.Header{
		"Authorization":       []string{"Bearer dummy"},
		"Proxy-Authorization": []string{"Basic dummy"},
		"Cookie":              []string{"s=1"},
	}}
	if err := safeClient.CheckRedirect(req, []*http.Request{{URL: uOrig}}); err != nil {
		t.Fatalf("same-host port redirect unexpectedly blocked: %v", err)
	}
	for _, hdr := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
		if req.Header.Get(hdr) != "" {
			t.Fatalf("expected %s stripped on port change", hdr)
		}
	}
	if err := safeClient.CheckRedirect(req, make([]*http.Request, 5)); err == nil {
		t.Fatal("expected 5-redirect cap error")
	}

	// newSafeOAuthHTTPClient blocks redirects off sheets.googleapis.com or non-443.
	oauthClient := newSafeOAuthHTTPClient(time.Second)
	uOffHost, _ := url.Parse("https://example.com/v4")
	if err := oauthClient.CheckRedirect(&http.Request{URL: uOffHost}, []*http.Request{{URL: uOrig}}); err == nil {
		t.Fatal("expected OAuth redirect off sheets.googleapis.com blocked")
	}
	uWrongPort, _ := url.Parse("https://sheets.googleapis.com:8443/v4")
	if err := oauthClient.CheckRedirect(&http.Request{URL: uWrongPort}, []*http.Request{{URL: uOrig}}); err == nil {
		t.Fatal("expected OAuth redirect to non-443 blocked")
	}

	// fetchTabCSVBytes rejects BOM-prefixed HTML auth gate.
	htmlClient := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("\xef\xbb\xbf  <!DOCTYPE html><html>sign in</html>")),
				Header:     http.Header{"Content-Type": []string{"text/plain"}},
			}, nil
		}),
	}
	if _, err := fetchTabCSVBytes(context.Background(), htmlClient, "https://docs.example.invalid", "id", "Meta"); !errors.Is(err, ErrPublicSheetAuthGate) {
		t.Fatalf("expected ErrPublicSheetAuthGate, got %v", err)
	}

	// readBounded rejects nil reader, invalid limit, and limit+1.
	if _, err := readBounded(nil, 10); err == nil {
		t.Fatal("expected nil reader error")
	}
	if _, err := readBounded(strings.NewReader("a"), -1); err == nil {
		t.Fatal("expected negative limit error")
	}
	if _, err := readBounded(strings.NewReader("abcdef"), 5); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge, got %v", err)
	}
}

func TestSheetsHardenR281ConcurrentOAuthParseSafeDialAndNormalizeRace(t *testing.T) {
	validID := "1234567890ABCDEFGHIJ"
	client := &http.Client{
		Transport: r281RoundTripFunc(func(*http.Request) (*http.Response, error) {
			body := `{"valueRanges":[{"values":[["title"],["Concurrent"]]},{"values":[["question","type","correct_answer"],["Q1","number","42"]]}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	baseQuiz := DemoQuiz()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := loadFromURLWithOAuthClient(context.Background(), validID, "tok", "https://api.example.invalid", client); err != nil {
					t.Errorf("concurrent OAuth load failed: %v", err)
				}
				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/" + validID + "/edit")
				_, _ = ParseFlexibleFloat("1.234,56")
				_ = NormalizeImageURL("gs://bucket/img.png")
				_ = sanitizeSheetText("hello\u200bworld\u202e")
				_ = WithPracticeQuestions(baseQuiz, i%3, "fr")
				_ = IsBlockedIP(net.ParseIP("100.64.0.1"))
				_, _ = safeDialWithDeps(context.Background(), "tcp", "example.com:443",
					func(context.Context, string) ([]net.IPAddr, error) {
						return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
					},
					func(context.Context, string, string) (net.Conn, error) {
						return nil, errors.New("unused")
					},
				)
			}
		}(g)
	}
	wg.Wait()
}
