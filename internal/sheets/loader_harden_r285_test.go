package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestSheetsHardenR285NormalizeImageURLCaseInsensitiveSignatures(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "lowercase_x_goog_signature_preserved",
			in:   "https://storage.cloud.google.com/quiz-bucket/img.png?authuser=0&x-goog-signature=dummy-sig",
			want: "https://storage.cloud.google.com/quiz-bucket/img.png?authuser=0&x-goog-signature=dummy-sig",
		},
		{
			name: "lowercase_signature_preserved",
			in:   "https://storage.cloud.google.com/quiz-bucket/img.png?signature=dummy-sig&authuser=1",
			want: "https://storage.cloud.google.com/quiz-bucket/img.png?signature=dummy-sig&authuser=1",
		},
		{
			name: "mixed_case_signature_preserved",
			in:   "https://storage.cloud.google.com/quiz-bucket/img.png?X-goog-Signature=dummy-sig",
			want: "https://storage.cloud.google.com/quiz-bucket/img.png?X-goog-Signature=dummy-sig",
		},
		{
			name: "unsigned_console_rewritten",
			in:   "https://storage.cloud.google.com/quiz-bucket/img.png?authuser=2&v=5",
			want: "https://storage.googleapis.com/quiz-bucket/img.png?v=5",
		},
		{
			name: "gs_missing_object_unchanged",
			in:   "gs://quiz-bucket/",
			want: "gs://quiz-bucket/",
		},
		{
			name: "gs_missing_bucket_unchanged",
			in:   "gs:///path/img.png",
			want: "gs:///path/img.png",
		},
		{
			name: "image_formula_wrapping_gs",
			in:   `=IMAGE("gs://quiz-bucket/assets/pic.png", 1)`,
			want: "https://storage.googleapis.com/quiz-bucket/assets/pic.png",
		},
		{
			name: "drive_u_path_preserves_resourcekey",
			in:   "https://drive.google.com/file/u/0/d/ABCDEFGHIJKL/view?resourcekey=RK-99&usp=sharing",
			want: "https://drive.google.com/thumbnail?id=ABCDEFGHIJKL&resourcekey=RK-99&sz=w1600",
		},
		{
			name: "dropbox_scl_fi_replaces_dl",
			in:   "http://www.dropbox.com/scl/fi/abcdef12345/pic.png?rlkey=rk1&dl=0",
			want: "https://www.dropbox.com/scl/fi/abcdef12345/pic.png?raw=1&rlkey=rk1",
		},
		{
			name: "drive_with_userinfo_unchanged",
			in:   "https://user:pass@drive.google.com/file/d/ABCDEFGHIJKL/view",
			want: "https://user:pass@drive.google.com/file/d/ABCDEFGHIJKL/view",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeImageURL(tc.in); got != tc.want {
				t.Fatalf("NormalizeImageURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSheetsHardenR285OAuthTabResolutionAndBounds(t *testing.T) {
	const sheetID = "1AbCdEfGhIjKlMnOpQrStUvWx"
	rawURL := "https://docs.google.com/spreadsheets/d/" + sheetID + "/edit"

	var mode atomic.Value
	mode.Store("non_native")
	var lastRanges atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load().(string)
		switch {
		case strings.Contains(r.URL.Path, "values:batchGet"):
			if strings.Contains(r.URL.RawQuery, "ranges=Meta&ranges=Questions") {
				w.WriteHeader(http.StatusBadRequest)
				if m == "non_native" {
					_, _ = w.Write([]byte(`{"error":{"status":"FAILED_PRECONDITION"}}`))
				} else {
					_, _ = w.Write([]byte(`{"error":{"message":"Unable to parse range"}}`))
				}
				return
			}
			q, _ := url.ParseQuery(r.URL.RawQuery)
			lastRanges.Store(strings.Join(q["ranges"], "|"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"valueRanges": []map[string]any{
					{
						"values": [][]any{
							{"question", "option_a", "option_b", "correct_option"},
							{"Q1", "Yes", "No", "A"},
						},
					},
				},
			})
		default:
			if m == "quoted_tab" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"properties": map[string]any{"title": "Fallback Title"},
					"sheets": []map[string]any{
						{"properties": map[string]any{"title": "Team's Quiz"}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{"title": "Empty Tabs"},
				"sheets": []map[string]any{
					{"properties": map[string]any{"title": "Meta"}},
					{"properties": map[string]any{"title": "   "}},
				},
			})
		}
	}))
	defer srv.Close()

	// Non-native spreadsheet returns descriptive error.
	if _, err := LoadFromURLWithOAuthAndBase(t.Context(), rawURL, "dummy-token-r285", srv.URL); err == nil || !strings.Contains(err.Error(), "not a native Google Sheet") {
		t.Fatalf("expected non-native error, got %v", err)
	}

	// Apostrophe in fallback tab name is single-quote escaped and spreadsheet title is used.
	mode.Store("quoted_tab")
	spec, err := LoadFromURLWithOAuthAndBase(t.Context(), rawURL, "dummy-token-r285", srv.URL)
	if err != nil {
		t.Fatalf("quoted_tab fallback failed: %v", err)
	}
	if spec.Title != "Fallback Title" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: title=%q len=%d", spec.Title, len(spec.Questions))
	}
	if got := lastRanges.Load().(string); got != "'Team''s Quiz'" {
		t.Fatalf("quoted range = %q, want %q", got, "'Team''s Quiz'")
	}

	// Only Meta + blank tab returns error.
	mode.Store("only_meta")
	if _, err := LoadFromURLWithOAuthAndBase(t.Context(), rawURL, "dummy-token-r285", srv.URL); err == nil || !strings.Contains(err.Error(), "Questions") {
		t.Fatalf("expected missing Questions tab error, got %v", err)
	}

	// anyMatrixToStringsBounded exact boundary and type conversions.
	exact := [][]any{{strings.Repeat("x", maxCSVRowBytes)}}
	if _, err := anyMatrixToStringsBounded(exact, maxCSVRowBytes); err != nil {
		t.Fatalf("exact maxCSVRowBytes should pass: %v", err)
	}
	over := [][]any{{strings.Repeat("x", maxCSVRowBytes), "y"}}
	if _, err := anyMatrixToStringsBounded(over, maxCSVRowBytes); !errors.Is(err, ErrCSVRowTooLarge) {
		t.Fatalf("over maxCSVRowBytes err = %v, want ErrCSVRowTooLarge", err)
	}
	converted, err := anyMatrixToStringsBounded([][]any{{nil, "ok", float64(42.5), true}}, 128)
	if err != nil || converted[0][0] != "" || converted[0][2] != "42.5" || converted[0][3] != "true" {
		t.Fatalf("unexpected conversion: %+v err=%v", converted, err)
	}
}

func TestSheetsHardenR285ParseRowsMCQAliasesAndNumberTol(t *testing.T) {
	// Sparse MCQ options: only B and C populated.
	headers := []string{"type", "question", "option_a", "option_b", "option_c", "correct_option", "correct_answer", "tolerance", "image_url"}
	spec, err := ParseRows("s1", nil, [][]string{
		headers,
		{"mcq", "Q sparse 1", "", "Mars", "Venus", "B", "", "", ""},
		{"mcq", "Q sparse 2", "", "Mars", "Venus", "Choix 2)", "", "", ""},
		{"mcq", "Q sparse 3", "", "Mars", "Venus", "Option C:", "", "", ""},
		{"text", "Q text", "", "", "", "", "alpha||beta|", "", ""},
		{"number", "Q num", "", "", "", "", "3,14", "-0.0", ""},
	})
	if err != nil {
		t.Fatalf("ParseRows valid sparse failed: %v", err)
	}
	if spec.Questions[0].CorrectIndex != 0 || spec.Questions[1].CorrectIndex != 1 || spec.Questions[2].CorrectIndex != 1 {
		t.Fatalf("unexpected MCQ indices: %d, %d, %d", spec.Questions[0].CorrectIndex, spec.Questions[1].CorrectIndex, spec.Questions[2].CorrectIndex)
	}
	if len(spec.Questions[3].AcceptedAnswers) != 2 || spec.Questions[3].AcceptedAnswers[0] != "alpha" || spec.Questions[3].AcceptedAnswers[1] != "beta" {
		t.Fatalf("unexpected aliases: %+v", spec.Questions[3].AcceptedAnswers)
	}
	if spec.Questions[4].Tolerance != 0 || math.Signbit(spec.Questions[4].Tolerance) {
		t.Fatalf("tolerance -0.0 must normalize to +0.0, got %v", spec.Questions[4].Tolerance)
	}

	badRows := []struct {
		name string
		row  []string
		want string
	}{
		{"sparse_mcq_missing_letter_A", []string{"mcq", "Q", "", "Mars", "Venus", "A", "", "", ""}, "invalid correct_option"},
		{"sparse_mcq_pos_3_oob", []string{"mcq", "Q", "", "Mars", "Venus", "3", "", "", ""}, "invalid correct_option"},
		{"text_only_pipes", []string{"text", "Q", "", "", "", "", "|||", "", ""}, "missing correct_answer"},
		{"text_zwsp_only", []string{"text", "Q", "", "", "", "", "\u200b", "", ""}, "missing correct_answer"},
		{"text_zwsp_todo", []string{"text", "Q", "", "", "", "", "\u200bTODO: fill", "", ""}, "missing correct_answer"},
		{"text_too_many_aliases", []string{"text", "Q", "", "", "", "", strings.Repeat("a|", MaxAnswerAliases+1), "", ""}, "maximum"},
		{"number_negative_tol", []string{"number", "Q", "", "", "", "", "10", "-1", "", ""}, "tolerance"},
		{"image_url_zwsp_in_formula", []string{"mcq", "Q", "A", "B", "", "A", "", "", "=IMAGE(\"https://example.test/a\u200b.png\")"}, "control or format"},
	}
	for _, tc := range badRows {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseRows("s1", nil, [][]string{headers, tc.row}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestSheetsHardenR285SafeDialAndBlockedIPv6Ranges(t *testing.T) {
	ipCases := []struct {
		ip      string
		blocked bool
	}{
		{"::ffff:0:127.0.0.1", true},  // SIIT loopback
		{"::ffff:0:8.8.8.8", false},   // SIIT public
		{"::ffff:198.51.100.1", true}, // v4-mapped TEST-NET-2
		{"::ffff:8.8.8.8", false},     // v4-mapped public
		{"64:ff9b::8.8.8.8", true},    // NAT64
		{"64:ff9b:1::1", true},        // local-use NAT64
		{"2001:db8::1", true},         // documentation
		{"2001:2::1", true},           // benchmarking
		{"2002:c000:0201::", true},    // 6to4
		{"2001:0::1", true},           // Teredo
		{"100::1", true},              // discard
		{"fec0::1", true},             // site-local
		{"1.1.1.1", false},            // public v4
	}
	for _, tc := range ipCases {
		parsed := net.ParseIP(tc.ip)
		if parsed == nil {
			t.Fatalf("failed to parse IP %q", tc.ip)
		}
		if got := IsBlockedIP(parsed); got != tc.blocked {
			t.Errorf("IsBlockedIP(%s) = %v, want %v", tc.ip, got, tc.blocked)
		}
	}

	// Zone ID host rejected immediately.
	if _, err := safeDialWithDeps(t.Context(), "tcp", "[fe80::1%eth0]:443", nil, nil); err == nil {
		t.Fatal("zone-ID host must be blocked")
	}

	// Mixed safe + blocked resolution refuses to dial even the safe IP.
	dialCalls := 0
	_, err := safeDialWithDeps(
		t.Context(),
		"tcp",
		"mixed.example.test:443",
		func(ctx context.Context, host string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("127.0.0.1")}}, nil
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCalls++
			return nil, errors.New("should not dial")
		},
	)
	if err == nil || dialCalls != 0 {
		t.Fatalf("mixed DNS must abort before dialing: err=%v dialCalls=%d", err, dialCalls)
	}

	// Fallback across multiple safe IPs succeeds on the second address.
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	var dialed []string
	conn, err := safeDialWithDeps(
		t.Context(),
		"tcp",
		"ok.example.test:443",
		func(ctx context.Context, host string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("1.1.1.1")}}, nil
		},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			if len(dialed) == 1 {
				return nil, errors.New("first unreachable")
			}
			return c1, nil
		},
	)
	if err != nil || conn != c1 || len(dialed) != 2 || dialed[1] != "1.1.1.1:443" {
		t.Fatalf("expected fallback to second safe IP: err=%v dialed=%v", err, dialed)
	}

	// Canceled context short-circuits.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := safeDialWithDeps(canceled, "tcp", "ok.example.test:443", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestSheetsHardenR285ConcurrentNormalizeParseFloatAndDialRace(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				_ = NormalizeImageURL("https://storage.cloud.google.com/b/img.png?signature=dummy&authuser=0")
				_ = NormalizeImageURL(`=IMAGE("gs://b/assets/img.png", 1)`)
				if _, err := ParseFlexibleFloat("1\u202f234,56"); err != nil {
					t.Errorf("ParseFlexibleFloat failed: %v", err)
				}
				if !IsBlockedIP(net.ParseIP("::ffff:0:127.0.0.1")) {
					t.Errorf("expected SIIT loopback blocked")
				}
				_, err := safeDialWithDeps(
					t.Context(),
					"tcp",
					"safe.example.test:443",
					func(ctx context.Context, host string) ([]net.IPAddr, error) {
						return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP("198.51.100.2")}}, nil
					},
					func(ctx context.Context, network, addr string) (net.Conn, error) {
						t.Errorf("unexpected dial in goroutine %d", id)
						return nil, errors.New("unexpected")
					},
				)
				if err == nil {
					t.Errorf("expected mixed IP block in goroutine %d", id)
				}
				_, _ = ParseRows("race", nil, [][]string{
					{"question", "option_a", "option_b", "correct_option"},
					{"Q", "Yes", "No", "A"},
				})
			}
		}(g)
	}
	wg.Wait()
}
