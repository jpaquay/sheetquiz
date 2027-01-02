package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type r258SheetsRTFunc func(*http.Request) (*http.Response, error)

func (fn r258SheetsRTFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestSheetsHardenR258ParseRowsAliasMatrixAndFlexibleFloatEdges(t *testing.T) {
	opts := []indexedOpt{
		{letter: 'A', text: "Alpha"},
		{letter: 'C', text: "Gamma"},
		{letter: 'D', text: "Delta"},
	}
	if got := resolveMCQCorrectIndex("choice c.)", opts); got != 1 {
		t.Errorf("choice c.) = %d, want 1", got)
	}
	if got := resolveMCQCorrectIndex("option 2:", opts); got != 1 {
		t.Errorf("option 2: = %d, want 1", got)
	}
	if got := resolveMCQCorrectIndex("choix delta", opts); got != 2 {
		t.Errorf("choix delta = %d, want 2", got)
	}
	if got := resolveMCQCorrectIndex("B", opts); got != -1 {
		t.Errorf("missing sparse letter B = %d, want -1", got)
	}

	// Open question with only pipe separators and whitespace must fail.
	if _, err := ParseRows("s-r258", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Empty alias?", "text", " | | "},
	}); err == nil {
		t.Fatal("expected error for pipe-only correct_answer")
	}

	// TODO prefix revealed after sanitizing zero-width format rune must fail.
	if _, err := ParseRows("s-r258", nil, [][]string{
		{"question", "type", "correct_answer"},
		{"Placeholder?", "text", "\u200btodo answer"},
	}); err == nil {
		t.Fatal("expected error for zero-width-prefixed TODO answer")
	}

	// Valid 3-byte U+FFFD replacement rune is preserved while raw invalid byte 0xff is stripped.
	if got := sanitizeSheetText("ok\ufffd\xffend"); got != "ok\ufffdend" {
		t.Errorf("sanitizeSheetText valid U+FFFD vs invalid byte = %q, want ok\ufffdend", got)
	}

	floatCases := []struct {
		in   string
		want float64
	}{
		{"1,5e2", 150},
		{"12,345,678", 12345678},
		{"1.234.567", 1234567},
		{"0,123", 0.123},
		{"\u22120", 0},
	}
	for _, tc := range floatCases {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseFlexibleFloat(%q) = (%v, %v), want (%v, nil)", tc.in, got, err, tc.want)
		}
	}
	for _, bad := range []string{"1,,2", "1..2", "   ", ""} {
		if got, err := ParseFlexibleFloat(bad); err == nil {
			t.Errorf("ParseFlexibleFloat(%q) = %v, want error", bad, got)
		}
	}
}

func TestSheetsHardenR258NormalizeImageURLAndOAuthQuoteEdges(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   `=IMAGE("https://drive.google.com/file/d/ABC123def456/view")`,
			want: "https://drive.google.com/thumbnail?id=ABC123def456&sz=w1600",
		},
		{
			in:   "gs://my-bucket/",
			want: "gs://my-bucket/",
		},
		{
			in:   "gs:///object.png",
			want: "gs:///object.png",
		},
		{
			in:   "https://storage.cloud.google.com/my-bucket/pic.png?authuser=2&foo=bar",
			want: "https://storage.googleapis.com/my-bucket/pic.png?foo=bar",
		},
		{
			in:   "https://storage.cloud.google.com/my-bucket/pic.png?authuser=2&X-Goog-Signature=sig123",
			want: "https://storage.cloud.google.com/my-bucket/pic.png?authuser=2&X-Goog-Signature=sig123",
		},
		{
			in:   "https://www.dropbox.com/scl/fi/id1/pic.png?rlkey=k1&dl=0",
			want: "https://www.dropbox.com/scl/fi/id1/pic.png?raw=1&rlkey=k1",
		},
		{
			in:   "https://drive.usercontent.google.com/download?id=XYZ987uvw654&export=view&resourcekey=rk1",
			want: "https://drive.google.com/thumbnail?id=XYZ987uvw654&resourcekey=rk1&sz=w1600",
		},
	}
	for _, tc := range cases {
		if got := NormalizeImageURL(tc.in); got != tc.want {
			t.Errorf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := quoteSheetRange("Quiz's Items"); got != "'Quiz''s Items'" {
		t.Errorf("quoteSheetRange = %q, want 'Quiz''s Items'", got)
	}

	// anyMatrixToStringsBounded handles heterogeneous types and enforces row byte limit.
	rows, err := anyMatrixToStringsBounded([][]any{{nil, "hi", float64(42.5), true, []int{1}}}, 16)
	if err != nil {
		t.Fatalf("anyMatrixToStringsBounded unexpected error: %v", err)
	}
	if rows[0][0] != "" || rows[0][1] != "hi" || rows[0][2] != "42.5" || rows[0][3] != "true" || rows[0][4] != "[1]" {
		t.Fatalf("unexpected matrix conversion: %+v", rows)
	}
	if _, err := anyMatrixToStringsBounded([][]any{{"abcd", "efgh"}}, 7); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("expected ErrCSVRowTooLarge, got %v", err)
	}

	// resolveOAuthTabsAndFetch preserves trailing-space Meta tab and uppercase QUESTION tab.
	var gotRanges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "values:batchGet") {
			gotRanges = r.URL.Query()["ranges"]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"valueRanges": []map[string]any{
					{"values": [][]any{{"title"}, {"Quoted Tab Quiz"}}},
					{"values": [][]any{{"question", "type", "correct_answer"}, {"2+2?", "number", "4"}}},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"properties": map[string]string{"title": "Fallback Title"},
			"sheets": []map[string]any{
				{"properties": map[string]string{"title": "   "}},
				{"properties": map[string]string{"title": "Meta "}},
				{"properties": map[string]string{"title": "Quiz's Notes"}},
				{"properties": map[string]string{"title": "QUESTION"}},
			},
		})
	}))
	defer srv.Close()

	spec, err := resolveOAuthTabsAndFetch(context.Background(), srv.Client(), srv.URL, "sheet-r258", "tok-r258")
	if err != nil {
		t.Fatalf("resolveOAuthTabsAndFetch failed: %v", err)
	}
	if spec.Title != "Quoted Tab Quiz" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if len(gotRanges) != 2 || gotRanges[0] != "'Meta '" || gotRanges[1] != "'QUESTION'" {
		t.Fatalf("unexpected batch ranges: %+v", gotRanges)
	}
}

func TestSheetsHardenR258SafeDialContextAndRedirectHeaderStripping(t *testing.T) {
	t.Run("mixed_dns_blocks_before_dialing_public_ip", func(t *testing.T) {
		dialed := false
		_, err := safeDialWithDeps(
			context.Background(),
			"tcp",
			"dual.example.test:443",
			func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{
					{IP: net.ParseIP("93.184.216.34")},
					{IP: net.ParseIP("169.254.169.254")},
				}, nil
			},
			func(_ context.Context, _, _ string) (net.Conn, error) {
				dialed = true
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		)
		if err == nil || dialed {
			t.Fatalf("expected mixed DNS blocked before dial, got err=%v dialed=%v", err, dialed)
		}
	})

	t.Run("dial_fallback_to_second_public_ip", func(t *testing.T) {
		var attempts []string
		conn, err := safeDialWithDeps(
			context.Background(),
			"tcp",
			"ha.example.test:443",
			func(_ context.Context, _ string) ([]net.IPAddr, error) {
				return []net.IPAddr{
					{IP: net.ParseIP("93.184.216.34")},
					{IP: net.ParseIP("1.1.1.1")},
				}, nil
			},
			func(_ context.Context, _, addr string) (net.Conn, error) {
				attempts = append(attempts, addr)
				if strings.HasPrefix(addr, "93.184.216.34:") {
					return nil, errors.New("first ip unreachable")
				}
				c1, c2 := net.Pipe()
				_ = c2.Close()
				return c1, nil
			},
		)
		if err != nil {
			t.Fatalf("expected fallback dial to succeed, got %v", err)
		}
		_ = conn.Close()
		if len(attempts) != 2 {
			t.Fatalf("attempts = %+v, want 2", attempts)
		}
	})

	t.Run("post_lookup_cancel_and_zone_id_block", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := safeDialWithDeps(
			ctx,
			"tcp",
			"cancel.example.test:443",
			func(_ context.Context, _ string) ([]net.IPAddr, error) {
				cancel()
				return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
			},
			func(_ context.Context, _, _ string) (net.Conn, error) {
				t.Fatal("dial must not be called after context cancellation")
				return nil, nil
			},
		)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}

		if _, err := safeDialWithDeps(context.Background(), "tcp", "[fe80::1%eth0]:443", nil, nil); err == nil {
			t.Fatal("expected IPv6 zone ID to be blocked")
		}
	})

	t.Run("redirect_strips_sensitive_headers_cross_port_and_cross_host", func(t *testing.T) {
		c := NewSafeHTTPClient(0)
		var capturedHeaders []http.Header
		c.Transport = r258SheetsRTFunc(func(req *http.Request) (*http.Response, error) {
			capturedHeaders = append(capturedHeaders, req.Header.Clone())
			switch len(capturedHeaders) {
			case 1:
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://a.example.test:8443/next"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			case 2:
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://b.example.test/final"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			default:
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    req,
				}, nil
			}
		})

		req, err := http.NewRequest(http.MethodGet, "https://a.example.test/start", nil)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Authorization", "Bearer dummy-tok")
		req.Header.Set("Proxy-Authorization", "Basic dummy")
		req.Header.Set("Cookie", "sid=dummy")

		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("client.Do failed: %v", err)
		}
		_ = resp.Body.Close()
		if len(capturedHeaders) != 3 {
			t.Fatalf("captured %d requests, want 3", len(capturedHeaders))
		}
		for idx := 1; idx <= 2; idx++ {
			for _, hdr := range []string{"Authorization", "Proxy-Authorization", "Cookie"} {
				if got := capturedHeaders[idx].Get(hdr); got != "" {
					t.Errorf("hop %d leaked %s=%q", idx, hdr, got)
				}
			}
		}
	})
}

func TestSheetsHardenR258ConcurrentParseNormalizeAndDialRace(t *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = ParseFlexibleFloat("12,345.67")
				_, _ = ParseFlexibleFloat("\u22121\u202f234,5")
				_ = NormalizeImageURL(`=IMAGE("https://drive.google.com/file/d/ABC123def456/view")`)
				_ = sanitizeSheetText("hello\u200b\ufffdworld")
				_, _ = anyMatrixToStringsBounded([][]any{{"a", float64(j), true}}, 32)
				_, _ = ParseRows("race-r258", [][]string{{"title"}, {"Race"}}, [][]string{
					{"question", "type", "correct_answer"},
					{"1+1?", "number", "2"},
				})
				conn, err := safeDialWithDeps(
					context.Background(),
					"tcp",
					"ok.example.test:443",
					func(_ context.Context, _ string) ([]net.IPAddr, error) {
						return []net.IPAddr{{IP: net.ParseIP("93.184.216.34")}}, nil
					},
					func(_ context.Context, _, _ string) (net.Conn, error) {
						c1, c2 := net.Pipe()
						_ = c2.Close()
						return c1, nil
					},
				)
				if err == nil && conn != nil {
					_ = conn.Close()
				}
			}
		}()
	}
	wg.Wait()
}
