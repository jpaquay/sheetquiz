package sheets

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSheetsHardenR287NormalizeImageURLTrailingDotAndSignedPreservation(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "drive_trailing_dot",
			in:   "https://drive.google.com./file/d/1234567890abcdef/view?usp=sharing",
			want: "https://drive.google.com/thumbnail?id=1234567890abcdef&sz=w1600",
		},
		{
			name: "drive_thumbnail_custom_sz_and_resourcekey",
			in:   "https://drive.google.com./thumbnail?id=1234567890abcdef&sz=w800&resourcekey=rk-val",
			want: "https://drive.google.com/thumbnail?id=1234567890abcdef&resourcekey=rk-val&sz=w800",
		},
		{
			name: "gcs_console_trailing_dot",
			in:   "https://storage.cloud.google.com./bucket-a/img.png?authuser=0",
			want: "https://storage.googleapis.com/bucket-a/img.png",
		},
		{
			name: "gcs_console_trailing_dot_signed_preserved",
			in:   "https://storage.cloud.google.com./bucket-a/img.png?x-goog-signature=deadbeef&authuser=0",
			want: "https://storage.cloud.google.com./bucket-a/img.png?x-goog-signature=deadbeef&authuser=0",
		},
		{
			name: "gcs_api_trailing_dot_preserved",
			in:   "https://storage.googleapis.com./bucket-a/img.png?Signature=sig1&Expires=999",
			want: "https://storage.googleapis.com./bucket-a/img.png?Signature=sig1&Expires=999",
		},
		{
			name: "dropbox_trailing_dot",
			in:   "https://www.dropbox.com./s/abc123/pic.png?dl=0",
			want: "https://www.dropbox.com./s/abc123/pic.png?raw=1",
		},
		{
			name: "image_formula_single_quoted",
			in:   "=IMAGE('https://drive.google.com./file/d/abcdefghij12345/view', 2)",
			want: "https://drive.google.com/thumbnail?id=abcdefghij12345&sz=w1600",
		},
		{
			name: "gs_trailing_slash_no_object_unchanged",
			in:   "gs://bucket-only/",
			want: "gs://bucket-only/",
		},
		{
			name: "angle_wrapped_gs",
			in:   "<GS://bucket-a/path/to/pic.png>",
			want: "https://storage.googleapis.com/bucket-a/path/to/pic.png",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeImageURL(tc.in); got != tc.want {
				t.Fatalf("NormalizeImageURL(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSheetsHardenR287ResolveOAuthTabsSecondBatchGetForbiddenAndErrors(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz"

	for _, tc := range []struct {
		name       string
		batchCode  int
		batchBody  string
		wantErrIs  error
		wantErrSub string
	}{
		{
			name:      "second_batchget_forbidden",
			batchCode: http.StatusForbidden,
			batchBody: `{}`,
			wantErrIs: ErrSheetForbidden,
		},
		{
			name:      "second_batchget_unauthorized",
			batchCode: http.StatusUnauthorized,
			batchBody: `{}`,
			wantErrIs: ErrOAuthTokenExpired,
		},
		{
			name:       "second_batchget_500",
			batchCode:  http.StatusInternalServerError,
			batchBody:  `{}`,
			wantErrSub: "status 500",
		},
		{
			name:       "second_batchget_missing_ranges",
			batchCode:  http.StatusOK,
			batchBody:  `{"valueRanges":[{"values":[["title"],["T"]]}]}`,
			wantErrSub: "missing Meta or Questions range",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				switch calls {
				case 1:
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range: Meta"}}`))
				case 2:
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"properties":{"title":"Quiz Title"},"sheets":[{"properties":{"title":"Meta"}},{"properties":{"title":"Team's Questions"}}]}`))
				default:
					if !strings.Contains(r.URL.RawQuery, url.QueryEscape("'Team''s Questions'")) {
						t.Errorf("expected quoted tab name in batchGet query, got %q", r.URL.RawQuery)
					}
					w.WriteHeader(tc.batchCode)
					_, _ = w.Write([]byte(tc.batchBody))
				}
			}))
			defer srv.Close()

			_, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-r287", srv.URL)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Fatalf("err = %v, want errors.Is(%v)", err, tc.wantErrIs)
			}
			if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}

	// Questions-only fallback missing range error.
	calls := 0
	srvQOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{}`))
		case 2:
			_, _ = w.Write([]byte(`{"properties":{"title":"Only Q"},"sheets":[{"properties":{"title":"Sheet1"}}]}`))
		default:
			_, _ = w.Write([]byte(`{"valueRanges":[]}`))
		}
	}))
	defer srvQOnly.Close()
	if _, err := LoadFromURLWithOAuthAndBase(context.Background(), sheetID, "tok-r287", srvQOnly.URL); err == nil || !strings.Contains(err.Error(), "missing Questions range") {
		t.Fatalf("expected missing Questions range error, got %v", err)
	}
}

func TestSheetsHardenR287ParseRowsNumberTolerancePracticeAndLangEdges(t *testing.T) {
	meta := [][]string{
		{"title", "default_time_sec", "scoring_mode", "lang"},
		{"R287 Quiz", "30", "vitesse", "fr_CA"},
	}
	qRows := [][]string{
		{"question", "type", "option_a", "option_b", "correct_option", "correct_answer", "tolerance", "points_multiplier", "warmup", "essai"},
		{"Num Q?", "nombre", "", "", "", "1,000 | 1000", "-0.0", "1,5", "waar", ""},
		{"Open Q?", "short_text", "", "", "", "alpha | beta", "", "", "", "onwaar"},
	}
	spec, err := ParseRows("1AbCdEfGhIjKlMnOpQrStUvWxYz", meta, qRows)
	if err != nil {
		t.Fatalf("ParseRows valid: %v", err)
	}
	if spec.Lang != "fr" || spec.ScoringMode != "speed" || spec.DefaultTimeSec != 30 {
		t.Fatalf("unexpected spec meta: %+v", spec)
	}
	if !spec.Questions[0].Practice || spec.Questions[0].Tolerance != 0 || mathSignbit(spec.Questions[0].Tolerance) {
		t.Fatalf("expected Practice=true and +0.0 tolerance, got practice=%v tol=%v", spec.Questions[0].Practice, spec.Questions[0].Tolerance)
	}
	if spec.Questions[1].Practice {
		t.Fatal("expected second question Practice=false")
	}

	// Pipe-only open answer rejected.
	if _, err := ParseRows("1AbCdEfGhIjKlMnOpQrStUvWxYz", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Empty?", "text", "   |   "},
	}); err == nil {
		t.Fatal("expected error for pipe-only open answer")
	}

	// 20 aliases succeed, 21 aliases fail.
	aliases20 := strings.TrimSuffix(strings.Repeat("a|", MaxAnswerAliases), "|")
	if _, err := ParseRows("1AbCdEfGhIjKlMnOpQrStUvWxYz", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Aliases ok?", "text", aliases20},
	}); err != nil {
		t.Fatalf("20 aliases should succeed, got %v", err)
	}
	aliases21 := aliases20 + "|extra"
	if _, err := ParseRows("1AbCdEfGhIjKlMnOpQrStUvWxYz", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Aliases too many?", "text", aliases21},
	}); err == nil {
		t.Fatal("expected error for 21 answer aliases")
	}

	// Invalid bounds.
	for _, tc := range []struct {
		name string
		meta [][]string
		rows [][]string
	}{
		{"time_too_low", [][]string{{"default_time_sec"}, {"4"}}, [][]string{{"question", "correct_answer"}, {"Q", "a"}}},
		{"time_too_high", [][]string{{"default_time_sec"}, {"301"}}, [][]string{{"question", "correct_answer"}, {"Q", "a"}}},
		{"tol_negative", nil, [][]string{{"question", "type", "correct_answer", "tolerance"}, {"Q", "number", "5", "-0.1"}}},
		{"tol_nan", nil, [][]string{{"question", "type", "correct_answer", "tolerance"}, {"Q", "number", "5", "NaN"}}},
		{"mult_zero", nil, [][]string{{"question", "type", "correct_answer", "points_multiplier"}, {"Q", "text", "a", "0"}}},
		{"mult_over_10", nil, [][]string{{"question", "type", "correct_answer", "points_multiplier"}, {"Q", "text", "a", "10.01"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseRows("1AbCdEfGhIjKlMnOpQrStUvWxYz", tc.meta, tc.rows); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func mathSignbit(v float64) bool {
	return v == 0 && (1/v < 0)
}

func TestSheetsHardenR287SafeDialAndBlockedHostEdges(t *testing.T) {
	// Pre-canceled context fails before lookup.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	lookupCalled := false
	_, err := safeDialWithDeps(canceled, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		lookupCalled = true
		return nil, nil
	}, nil)
	if !errors.Is(err, context.Canceled) || lookupCalled {
		t.Fatalf("canceled ctx: err=%v lookupCalled=%v", err, lookupCalled)
	}

	// Empty DNS result fails closed.
	_, err = safeDialWithDeps(nil, "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return nil, nil
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "no IP addresses resolved") {
		t.Fatalf("empty dns err = %v", err)
	}

	// Mixed public + blocked IP (TEST-NET-1 192.0.2.1 is blocked) fails closed before dialing.
	dialCalled := false
	_, err = safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("192.0.2.1")}}, nil
	}, func(context.Context, string, string) (net.Conn, error) {
		dialCalled = true
		return nil, errors.New("should not dial")
	})
	if err == nil || !strings.Contains(err.Error(), "blocked destination IP") || dialCalled {
		t.Fatalf("mixed IP result: err=%v dialCalled=%v", err, dialCalled)
	}

	// Fallback across two safe IPs succeeds on the second.
	var tried []string
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	gotConn, err := safeDialWithDeps(context.Background(), "tcp", "example.com:443", func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
	}, func(_ context.Context, _, address string) (net.Conn, error) {
		tried = append(tried, address)
		if len(tried) == 1 {
			return nil, errors.New("first failed")
		}
		return c1, nil
	})
	if err != nil || gotConn != c1 || len(tried) != 2 {
		t.Fatalf("fallback dial: err=%v tried=%v", err, tried)
	}

	// Public client strips sensitive headers on cross-port redirect.
	pubClient := NewSafeHTTPClient(5 * time.Second)
	req, _ := http.NewRequest(http.MethodGet, "https://example.com:8443/next", nil)
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Proxy-Authorization", "Basic x")
	req.Header.Set("Cookie", "a=b")
	viaReq, _ := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	if err := pubClient.CheckRedirect(req, []*http.Request{viaReq}); err != nil {
		t.Fatalf("unexpected cross-port redirect error: %v", err)
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Proxy-Authorization") != "" || req.Header.Get("Cookie") != "" {
		t.Fatalf("expected sensitive headers stripped on cross-port redirect: %+v", req.Header)
	}

	// OAuth client refuses redirect off sheets.googleapis.com:443.
	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	offHost, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com:8443/x", nil)
	if err := oauthClient.CheckRedirect(offHost, []*http.Request{viaReq}); err == nil || !strings.Contains(err.Error(), "off sheets.googleapis.com") {
		t.Fatalf("expected off-host OAuth redirect error, got %v", err)
	}
}

func TestSheetsHardenR287ConcurrentNormalizeOAuthAndParseRace(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWxYz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["title"],["R287"]]},{"values":[["question","correct_answer"],["Q1","A1"]]}]}`))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = NormalizeImageURL("https://drive.google.com./file/d/1234567890abcdef/view")
				_, _ = ExtractSheetID("https://docs.google.com/spreadsheets/d/" + sheetID + "/edit")
				_, _ = ParseFlexibleFloat("1.234,56")
				_ = IsBlockedIP(net.ParseIP("2001:db8::1"))
				_, _ = ParseCSV(sheetID, strings.NewReader("title\nDemo\n"), strings.NewReader("question,correct_answer\nQ,A\n"))
			}
			_, _ = loadFromURLWithOAuthClient(context.Background(), sheetID, "tok-r287", srv.URL, srv.Client())
		}()
	}
	wg.Wait()
}
