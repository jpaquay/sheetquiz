package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExtractSheetID(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{
			name:  "full google sheets url",
			input: "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit#gid=0",
			want:  "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
		},
		{
			name:  "raw id",
			input: "  1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms  ",
			want:  "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
		},
		{
			name:    "too short",
			input:   "abc123",
			wantErr: true,
		},
		{
			name:    "non-sheets url",
			input:   "https://example.com/foo/bar",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractSheetID(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseCSVValid(t *testing.T) {
	meta := "title,default_time_sec,scoring_mode,webhook_url\nFriday Trivia,25,standard,https://script.google.com/macros/s/abc/exec\n"
	questions := strings.Join([]string{
		"type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec,image_url",
		"mcq,Capital of Belgium?,Brussels,Antwerp,Ghent,Bruges,a,,,15,https://example.com/be.png",
		",Go is compiled?,True,False,,,B,,,,",
		"number,Approximate number of bones in the human body?,,,,,,206,10,30,",
		"text,French word for coffee?,,,,,,Café|Cafe,,,",
		",,,,,,,,,, ", // blank row skipped
	}, "\n")

	spec, err := ParseCSV("sheet-123", strings.NewReader(meta), strings.NewReader(questions))
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if spec.Title != "Friday Trivia" {
		t.Fatalf("title = %q, want Friday Trivia", spec.Title)
	}
	if spec.DefaultTimeSec != 25 || spec.ScoringMode != "standard" {
		t.Fatalf("unexpected meta: %+v", spec)
	}
	if len(spec.Questions) != 4 {
		t.Fatalf("len(Questions) = %d, want 4", len(spec.Questions))
	}
	if spec.Questions[0].Type != QuestionTypeMCQ || spec.Questions[0].CorrectIndex != 0 || spec.Questions[0].TimeSec != 15 {
		t.Fatalf("unexpected q0: %+v", spec.Questions[0])
	}
	if len(spec.Questions[1].Options) != 2 || spec.Questions[1].CorrectIndex != 1 || spec.Questions[1].TimeSec != 25 {
		t.Fatalf("unexpected q1: %+v", spec.Questions[1])
	}
	if spec.Questions[2].Type != QuestionTypeNumber || spec.Questions[2].Tolerance != 10 || spec.Questions[2].CorrectAnswer != "206" {
		t.Fatalf("unexpected q2: %+v", spec.Questions[2])
	}
	if spec.Questions[3].Type != QuestionTypeText || len(spec.Questions[3].AcceptedAnswers) != 2 {
		t.Fatalf("unexpected q3: %+v", spec.Questions[3])
	}
}

func TestParseCSVErrors(t *testing.T) {
	meta := "title,default_time_sec,scoring_mode\nTest,20,speed\n"

	tests := []struct {
		name      string
		meta      string
		questions string
	}{
		{
			name:      "empty correct_option does not panic",
			meta:      meta,
			questions: "question,option_a,option_b,correct_option\nQ1,Yes,No,\n",
		},
		{
			name:      "correct_option out of range for 2-option question",
			meta:      meta,
			questions: "question,option_a,option_b,correct_option\nQ1,Yes,No,C\n",
		},
		{
			name:      "less than 2 options",
			meta:      meta,
			questions: "question,option_a,option_b,correct_option\nQ1,OnlyOne,,A\n",
		},
		{
			name:      "invalid image_url scheme",
			meta:      meta,
			questions: "question,option_a,option_b,correct_option,image_url\nQ1,Yes,No,A,javascript:alert(1)\n",
		},
		{
			name:      "non-https webhook_url rejected",
			meta:      "title,webhook_url\nTest,http://internal.local/hook\n",
			questions: "question,option_a,option_b,correct_option\nQ1,Yes,No,A\n",
		},
		{
			name:      "open number non-numeric answer rejected",
			meta:      meta,
			questions: "type,question,correct_answer\nnumber,How many?,abc\n",
		},
		{
			name:      "open question TODO answer rejected",
			meta:      meta,
			questions: "type,question,correct_answer\ntext,Who?,TODO\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCSV("id", strings.NewReader(tc.meta), strings.NewReader(tc.questions))
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestLoadFromURLWithBaseDetectsHTMLAuthGate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Sign in</body></html>"))
	}))
	defer srv.Close()

	_, err := LoadFromURLWithBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", srv.URL)
	if err == nil || !strings.Contains(err.Error(), "HTML sign-in page") {
		t.Fatalf("expected HTML sign-in page error, got: %v", err)
	}
}

func TestLoadFromURLWithBaseSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sheet := r.URL.Query().Get("sheet")
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		switch sheet {
		case "Meta":
			_, _ = w.Write([]byte("title,default_time_sec,scoring_mode\nCloud Quiz,20,speed\n"))
		case "Questions":
			_, _ = w.Write([]byte("question,option_a,option_b,correct_option\nIs K3s lightweight?,Yes,No,A\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	spec, err := LoadFromURLWithBase(context.Background(), "https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit", srv.URL)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Title != "Cloud Quiz" || len(spec.Questions) != 1 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
}

func TestLoadFromURLWithOAuthAndBaseSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-oauth-access-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/v4/spreadsheets/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/values:batchGet" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"valueRanges": []map[string]any{
				{
					"range": "Meta!A1:C2",
					"values": [][]any{
						{"title", "default_time_sec", "scoring_mode"},
						{"Private Team Quiz", 20, "speed"},
					},
				},
				{
					"range": "Questions!A1:I3",
					"values": [][]any{
						{"type", "question", "option_a", "option_b", "correct_option", "correct_answer", "tolerance", "time_sec"},
						{"mcq", "Q1?", "Oui", "Non", "A", "", "", 15},
						{"number", "Combien?", "", "", "", "42", 2, 25},
					},
				},
			},
		})
	}))
	defer srv.Close()

	spec, err := LoadFromURLWithOAuthAndBase(
		context.Background(),
		"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit",
		"test-oauth-access-token",
		srv.URL,
	)
	if err != nil {
		t.Fatalf("LoadFromURLWithOAuthAndBase failed: %v", err)
	}
	if spec.Title != "Private Team Quiz" || len(spec.Questions) != 2 {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if spec.Questions[1].Type != QuestionTypeNumber || spec.Questions[1].Tolerance != 2 {
		t.Fatalf("unexpected open question: %+v", spec.Questions[1])
	}
}

func TestLoadFromURLWithOAuthErrors(t *testing.T) {
	statusCode := http.StatusUnauthorized
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statusCode)
	}))
	defer srv.Close()

	_, err := LoadFromURLWithOAuthAndBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "expired", srv.URL)
	if !errors.Is(err, ErrOAuthTokenExpired) {
		t.Fatalf("expected ErrOAuthTokenExpired, got %v", err)
	}

	statusCode = http.StatusForbidden
	_, err = LoadFromURLWithOAuthAndBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", "no-access", srv.URL)
	if !errors.Is(err, ErrSheetForbidden) {
		t.Fatalf("expected ErrSheetForbidden, got %v", err)
	}
}

func TestSSRFURLValidationAndSafeDial(t *testing.T) {
	metaOK := "title,default_time_sec,scoring_mode\nTest,20,speed\n"
	qOK := "question,option_a,option_b,correct_option\nQ1,Yes,No,A\n"

	blockedTargets := []string{
		"https://127.0.0.1/hook",
		"https://10.0.0.1/hook",
		"https://172.16.5.4/hook",
		"https://192.168.1.10/hook",
		"https://169.254.169.254/latest/meta-data/",
		"https://[::1]/hook",
		"https://[fc00::1]/hook",
		"https://[fd12:3456:789a::1]/hook",
		"https://[::ffff:169.254.169.254]/hook",
		"https://[64:ff9b::169.254.169.254]/hook",
		"https://198.18.0.1/hook",
		"https://240.0.0.1/hook",
		"https://localhost/hook",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://2130706433/hook",
		"https://0x7f000001/hook",
		"https://user:pass@example.com/hook",
	}

	for _, target := range blockedTargets {
		t.Run("webhook_"+target, func(t *testing.T) {
			meta := "title,webhook_url\nTest," + target + "\n"
			if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qOK)); err == nil {
				t.Fatalf("expected SSRF webhook_url %q to be rejected", target)
			}
		})
		t.Run("image_"+target, func(t *testing.T) {
			q := "question,option_a,option_b,correct_option,image_url\nQ1,Yes,No,A," + target + "\n"
			if _, err := ParseCSV("id", strings.NewReader(metaOK), strings.NewReader(q)); err == nil {
				t.Fatalf("expected SSRF image_url %q to be rejected", target)
			}
		})
	}

	// SafeDialContext must also block dialing loopback / metadata IPs at connection time.
	for _, addr := range []string{"127.0.0.1:8080", "169.254.169.254:80", "[::1]:443", "localhost:8080"} {
		conn, err := SafeDialContext(context.Background(), "tcp", addr)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("SafeDialContext(%q) succeeded, expected SSRF block", addr)
		}
	}
}

func TestIsBlockedIPExtendedRanges(t *testing.T) {
	blocked := []string{
		"2002:c0a8:0101::1",      // 6to4 (2002::/16)
		"64:ff9b::7f00:1",        // NAT64 (64:ff9b::/96)
		"2001:0000:4136:e378::1", // Teredo (2001::/32)
		"198.18.0.1",             // Benchmarking (198.18.0.0/15)
		"198.19.255.254",         // Benchmarking upper bound
		"100.64.0.1",             // CGNAT
		"169.254.169.254",        // Link-local / cloud metadata
		"::ffff:127.0.0.1",       // IPv4-mapped loopback
	}
	for _, raw := range blocked {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("invalid test IP %q", raw)
		}
		if !IsBlockedIP(ip) {
			t.Fatalf("expected IsBlockedIP(%q) == true", raw)
		}
	}

	allowed := []string{
		"8.8.8.8",
		"1.1.1.1",
		"2606:4700:4700::1111",
		"2001:4860:4860::8888", // Public Google IPv6 (outside 2001::/32)
	}
	for _, raw := range allowed {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("invalid test IP %q", raw)
		}
		if IsBlockedIP(ip) {
			t.Fatalf("expected IsBlockedIP(%q) == false", raw)
		}
	}
}

func TestSafeDialMultiIPFallback(t *testing.T) {
	var dialed []string
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	conn, err := safeDialWithDeps(
		context.Background(),
		"tcp",
		"example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("2606:4700:4700::1111")},
				{IP: net.ParseIP("1.1.1.1")},
			}, nil
		},
		func(_ context.Context, _ string, addr string) (net.Conn, error) {
			dialed = append(dialed, addr)
			if len(dialed) == 1 {
				return nil, errors.New("network unreachable")
			}
			return c1, nil
		},
	)
	if err != nil {
		t.Fatalf("expected fallback to second IP to succeed, got %v", err)
	}
	if conn != c1 {
		t.Fatalf("unexpected conn returned")
	}
	if len(dialed) != 2 || dialed[0] != "[2606:4700:4700::1111]:443" || dialed[1] != "1.1.1.1:443" {
		t.Fatalf("unexpected dial sequence: %v", dialed)
	}

	// If any resolved IP is blocked, refuse before dialing anything.
	dialCount := 0
	_, err = safeDialWithDeps(
		context.Background(),
		"tcp",
		"mixed.example.com:443",
		func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{
				{IP: net.ParseIP("1.1.1.1")},
				{IP: net.ParseIP("169.254.169.254")},
			}, nil
		},
		func(_ context.Context, _ string, _ string) (net.Conn, error) {
			dialCount++
			return c1, nil
		},
	)
	if err == nil {
		t.Fatal("expected blocked IP in multi-IP list to be rejected")
	}
	if dialCount != 0 {
		t.Fatalf("expected 0 dial attempts when any resolved IP is blocked, got %d", dialCount)
	}
}

func TestSafeHTTPClientBlocksLoopbackForLoaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	safeClient := NewSafeHTTPClient(5 * time.Second)
	sheetID := "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	if _, err := loadFromURLWithClient(context.Background(), sheetID, srv.URL, safeClient); err == nil {
		t.Fatal("expected loadFromURLWithClient with safe client to block loopback")
	}
	if _, err := loadFromURLWithOAuthClient(context.Background(), sheetID, "tok", srv.URL, safeClient); err == nil {
		t.Fatal("expected loadFromURLWithOAuthClient with safe client to block loopback")
	}
}

func TestParseFlexibleFloat(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"1,000", 1000},
		{"1,000,000", 1000000},
		{"-1,000", -1000},
		{"1,234.56", 1234.56},
		{"1.234,56", 1234.56},
		{"3,14", 3.14},
		{"0,123", 0.123},
		{"1 000,5", 1000.5},
		{"1\u00a0000", 1000},
		{"42", 42},
		{"3.1415", 3.1415},
	}
	for _, tc := range cases {
		got, err := ParseFlexibleFloat(tc.in)
		if err != nil {
			t.Fatalf("ParseFlexibleFloat(%q) unexpected error: %v", tc.in, err)
		}
		if math.Abs(got-tc.want) > 1e-9 {
			t.Fatalf("ParseFlexibleFloat(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{"", "abc", "NaN", "Inf", "+Inf", "-Inf", "1,2,3"} {
		if v, err := ParseFlexibleFloat(bad); err == nil {
			t.Fatalf("ParseFlexibleFloat(%q) = %v, expected error", bad, v)
		}
	}
}

func TestParseCSVSparseMCQAndOptionalColumns(t *testing.T) {
	meta := "title,default_time_sec,scoring_mode\nEnhanced Quiz,20,speed\n"
	questions := strings.Join([]string{
		"type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec,image_url,image_alt,explanation,points_multiplier",
		// Sparse MCQ: option_a and option_c populated, option_b blank, correct_option=C -> compacted index 1
		"mcq,Sparse question?,Alpha,,Gamma,,C,,,,https://example.com/pic.png,A diagram,Gamma is right,2",
		// Number with multiple valid numeric aliases (quoted for CSV comma inside "1,000")
		`number,How many meters?,,,,,,"1000|1,000",5,20,,,,1.5`,
	}, "\n")

	spec, err := ParseCSV("sheet-enhanced", strings.NewReader(meta), strings.NewReader(questions))
	if err != nil {
		t.Fatalf("ParseCSV failed: %v", err)
	}
	if len(spec.Questions) != 2 {
		t.Fatalf("len(Questions) = %d, want 2", len(spec.Questions))
	}

	q0 := spec.Questions[0]
	if len(q0.Options) != 2 || q0.Options[0] != "Alpha" || q0.Options[1] != "Gamma" {
		t.Fatalf("unexpected sparse options: %+v", q0.Options)
	}
	if q0.CorrectIndex != 1 {
		t.Fatalf("sparse MCQ CorrectIndex = %d, want 1 (Gamma)", q0.CorrectIndex)
	}
	if q0.ImageAlt != "A diagram" || q0.Explanation != "Gamma is right" || q0.PointsMultiplier != 2 {
		t.Fatalf("unexpected optional fields: %+v", q0)
	}

	q1 := spec.Questions[1]
	if q1.PointsMultiplier != 1.5 || len(q1.AcceptedAnswers) != 2 {
		t.Fatalf("unexpected q1: %+v", q1)
	}
}

func TestParseCSVValidationHardening(t *testing.T) {
	meta := "title,default_time_sec,scoring_mode\nTest,20,speed\n"

	// 1. Sparse MCQ pointing to blank option_b must fail.
	qSparseBlank := "question,option_a,option_b,option_c,correct_option\nQ1,Alpha,,Gamma,B\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qSparseBlank)); err == nil {
		t.Fatal("expected error when correct_option points to blank option_b")
	}

	// 2. Number question with non-numeric second alias must fail.
	qBadAlias := "type,question,correct_answer\nnumber,How many?,42|forty-two\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qBadAlias)); err == nil {
		t.Fatal("expected error when second numeric alias is non-numeric")
	}

	// 3. Plain http:// image_url must be rejected (https:// enforced).
	qHTTPImg := "question,option_a,option_b,correct_option,image_url\nQ1,Yes,No,A,http://example.com/pic.png\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qHTTPImg)); err == nil {
		t.Fatal("expected http:// image_url to be rejected")
	}

	// 4. Prompt length cap enforced.
	longPrompt := strings.Repeat("a", MaxPromptRunes+1)
	qLongPrompt := "question,option_a,option_b,correct_option\n" + longPrompt + ",Yes,No,A\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qLongPrompt)); err == nil {
		t.Fatal("expected oversized prompt to be rejected")
	}

	// 5. Option length cap enforced.
	longOpt := strings.Repeat("b", MaxOptionRunes+1)
	qLongOpt := "question,option_a,option_b,correct_option\nQ1," + longOpt + ",No,A\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qLongOpt)); err == nil {
		t.Fatal("expected oversized option to be rejected")
	}

	// 6. Invalid points_multiplier rejected.
	qBadMult := "question,option_a,option_b,correct_option,points_multiplier\nQ1,Yes,No,A,0\n"
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(qBadMult)); err == nil {
		t.Fatal("expected points_multiplier=0 to be rejected")
	}

	// 7. MaxQuestions cap (200 allowed, 201 rejected).
	var sb200 strings.Builder
	sb200.WriteString("question,option_a,option_b,correct_option\n")
	for i := 0; i < MaxQuestions; i++ {
		sb200.WriteString("Q,Yes,No,A\n")
	}
	if spec, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(sb200.String())); err != nil || len(spec.Questions) != MaxQuestions {
		t.Fatalf("expected exactly %d questions to succeed, got err=%v", MaxQuestions, err)
	}
	sb200.WriteString("Q201,Yes,No,A\n")
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(sb200.String())); err == nil {
		t.Fatalf("expected %d questions to exceed MaxQuestions", MaxQuestions+1)
	}

	// 8. Oversized CSV (> 2 MiB) returns explicit ErrCSVTooLarge error instead of silent truncation.
	oversized := strings.Repeat("a", MaxCSVBytes+1)
	if _, err := ParseCSV("id", strings.NewReader(meta), strings.NewReader(oversized)); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge, got %v", err)
	}

	// Also verify fetchTabCSVBytes rejects > 2 MiB over HTTP.
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv")
		_, _ = w.Write([]byte(oversized))
	}))
	defer bigSrv.Close()
	if _, err := LoadFromURLWithBase(context.Background(), "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms", bigSrv.URL); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected LoadFromURLWithBase ErrCSVTooLarge, got %v", err)
	}
}

func TestSSRFExtendedIPv6SIITZonesAndRedirectChecks(t *testing.T) {
	for _, raw := range []string{
		"::ffff:0:127.0.0.1",
		"::ffff:0:169.254.169.254",
		"fec0::1",
		"100::1",
		"64:ff9b:1::127.0.0.1",
		"192.0.2.1",
		"2001:db8::1",
	} {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("invalid IP %q", raw)
		}
		if !IsBlockedIP(ip) {
			t.Fatalf("expected IsBlockedIP(%q) == true", raw)
		}
	}

	if err := validateHTTPSURL("https://[fe80::1%25eth0]/pic.png", true); err == nil {
		t.Fatal("expected IPv6 zone ID URL to be rejected")
	}

	client := NewSafeHTTPClient(5 * time.Second)
	if client.CheckRedirect == nil {
		t.Fatal("expected NewSafeHTTPClient to set CheckRedirect")
	}
	httpsReq, _ := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	httpTarget, _ := http.NewRequest(http.MethodGet, "http://example.com/downgrade", nil)
	if err := client.CheckRedirect(httpTarget, []*http.Request{httpsReq}); err == nil {
		t.Fatal("expected http:// redirect downgrade to be blocked")
	}
	privateTarget, _ := http.NewRequest(http.MethodGet, "https://127.0.0.1/secret", nil)
	if err := client.CheckRedirect(privateTarget, []*http.Request{httpsReq}); err == nil {
		t.Fatal("expected private IP redirect target to be blocked")
	}

	// anyMatrixToStrings preserves integer formatting for float64 cells.
	rows := anyMatrixToStrings([][]any{{"title", 1234567.0, true, nil}})
	if rows[0][1] != "1234567" || rows[0][2] != "true" || rows[0][3] != "" {
		t.Fatalf("unexpected anyMatrixToStrings formatting: %+v", rows)
	}
}

func TestNormalizeImageURL(t *testing.T) {
	const fileID = "1aBcDeFgHiJkLmNoPqRsTuVwXyZ012345"
	const signedGCS = "https://storage.googleapis.com/my-bucket/photo.jpg?X-Goog-Algorithm=GOOG4-RSA-SHA256&X-Goog-Credential=svc%40proj.iam.gserviceaccount.com%2F20261222%2Fauto%2Fstorage%2Fgoog4_request&X-Goog-Date=20261222T060000Z&X-Goog-Expires=3600&X-Goog-SignedHeaders=host&X-Goog-Signature=deadbeef"

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "drive file view sharing",
			in:   "https://drive.google.com/file/d/" + fileID + "/view?usp=sharing",
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive file view with resourcekey",
			in:   "https://drive.google.com/file/d/" + fileID + "/view?usp=drive_link&resourcekey=0-abc",
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&resourcekey=0-abc&sz=w1600",
		},
		{
			name: "drive file multi-account preview",
			in:   "https://drive.google.com/file/u/1/d/" + fileID + "/preview",
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive open link",
			in:   "https://drive.google.com/open?id=" + fileID,
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive uc export view",
			in:   "https://drive.google.com/uc?export=view&id=" + fileID,
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive usercontent download",
			in:   "https://drive.usercontent.google.com/download?id=" + fileID + "&export=view",
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive thumbnail adds default sz",
			in:   "https://drive.google.com/thumbnail?id=" + fileID,
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
		{
			name: "drive thumbnail preserves custom sz",
			in:   "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w800",
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w800",
		},
		{
			name: "lh3 googleusercontent unchanged",
			in:   "https://lh3.googleusercontent.com/d/" + fileID + "=w1600",
			want: "https://lh3.googleusercontent.com/d/" + fileID + "=w1600",
		},
		{
			name: "gcs public url unchanged",
			in:   "https://storage.googleapis.com/my-bucket/folder/photo.jpg",
			want: "https://storage.googleapis.com/my-bucket/folder/photo.jpg",
		},
		{
			name: "gcs v4 signed url preserved byte-for-byte",
			in:   signedGCS,
			want: signedGCS,
		},
		{
			name: "gcs console url rewritten",
			in:   "https://storage.cloud.google.com/my-bucket/photo.jpg?authuser=0",
			want: "https://storage.googleapis.com/my-bucket/photo.jpg",
		},
		{
			name: "gs uri rewritten",
			in:   "gs://my-bucket/folder/photo.jpg",
			want: "https://storage.googleapis.com/my-bucket/folder/photo.jpg",
		},
		{
			name: "dropbox share scl fi rewritten preserving rlkey",
			in:   "https://www.dropbox.com/scl/fi/xyz123/photo.jpg?rlkey=abc&dl=0",
			want: "https://www.dropbox.com/scl/fi/xyz123/photo.jpg?raw=1&rlkey=abc",
		},
		{
			name: "sheets IMAGE formula unwrapped",
			in:   `=IMAGE("https://example.com/pic.jpg")`,
			want: "https://example.com/pic.jpg",
		},
		{
			name: "sheets IMAGE formula with mode and drive url",
			in:   `=IMAGE('https://drive.google.com/file/d/` + fileID + `/view?usp=sharing', 1)`,
			want: "https://drive.google.com/thumbnail?id=" + fileID + "&sz=w1600",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeImageURL(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeImageURL(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMetaLangPracticeColumnAndWarmupGeneration(t *testing.T) {
	metaCSV := "title,default_time_sec,scoring_mode,lang\nQuiz Famille,20,speed,fr-FR\n"
	qCSV := "type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec,image_url,practice\n" +
		"mcq,Question essai ?,Oui,Non,,,A,,,,,true\n" +
		"mcq,Capitale ?,Lyon,Paris,Marseille,Lille,B,,,,,false\n" +
		"text,Prénom ?,,,,,,Jean,,,,oui\n"

	spec, err := ParseCSV("sheet-1", strings.NewReader(metaCSV), strings.NewReader(qCSV))
	if err != nil {
		t.Fatalf("ParseCSV valid lang+practice: %v", err)
	}
	if spec.Lang != "fr" {
		t.Fatalf("spec.Lang = %q, want fr", spec.Lang)
	}
	if len(spec.Questions) != 3 {
		t.Fatalf("len(Questions) = %d, want 3", len(spec.Questions))
	}
	if !spec.Questions[0].Practice || spec.Questions[1].Practice || !spec.Questions[2].Practice {
		t.Fatalf("unexpected Practice flags: [%v, %v, %v]", spec.Questions[0].Practice, spec.Questions[1].Practice, spec.Questions[2].Practice)
	}

	// Invalid Meta.lang
	if _, err := ParseCSV("sheet-1", strings.NewReader("title,lang\nTest,klingon\n"), strings.NewReader("type,question,option_a,option_b,correct_option\nmcq,Q,A,B,A\n")); err == nil {
		t.Fatal("expected error for unsupported Meta.lang")
	}
	// Invalid Questions.practice
	if _, err := ParseCSV("sheet-1", strings.NewReader("title,lang\nTest,en\n"), strings.NewReader("type,question,option_a,option_b,correct_option,practice\nmcq,Q,A,B,A,maybe\n")); err == nil {
		t.Fatal("expected error for invalid Questions.practice")
	}

	// PracticeQuestionsForLang & WithPracticeQuestions
	frPractice := PracticeQuestionsForLang("fr", 2, true)
	if len(frPractice) != 2 || !frPractice[0].Practice || !frPractice[1].Practice {
		t.Fatalf("unexpected PracticeQuestionsForLang: %+v", frPractice)
	}
	base := DemoQuizForLang("en")
	origLen := len(base.Questions)
	withP := WithPracticeQuestions(base, 2, "en")
	if len(base.Questions) != origLen {
		t.Fatalf("WithPracticeQuestions mutated base slice len: %d vs %d", len(base.Questions), origLen)
	}
	if len(withP.Questions) != origLen+2 || !withP.Questions[0].Practice || !withP.Questions[1].Practice || withP.Questions[2].Practice {
		t.Fatalf("WithPracticeQuestions order/practice flags invalid: len=%d", len(withP.Questions))
	}
}

func TestStarterSamplesENAndFRParseCleanly(t *testing.T) {
	cases := []struct {
		meta string
		q    string
		lang string
	}{
		{"sample-meta.csv", "sample-questions.csv", "en"},
		{"sample-meta-en.csv", "sample-questions-en.csv", "en"},
		{"sample-meta-fr.csv", "sample-questions-fr.csv", "fr"},
	}
	for _, tc := range cases {
		metaBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", tc.meta))
		if err != nil {
			t.Fatalf("read %s: %v", tc.meta, err)
		}
		qBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", tc.q))
		if err != nil {
			t.Fatalf("read %s: %v", tc.q, err)
		}
		spec, err := ParseCSV(tc.meta, strings.NewReader(string(metaBytes)), strings.NewReader(string(qBytes)))
		if err != nil {
			t.Fatalf("ParseCSV %s: %v", tc.meta, err)
		}
		if spec.Lang != tc.lang {
			t.Fatalf("%s spec.Lang = %q, want %q", tc.meta, spec.Lang, tc.lang)
		}
		if len(spec.Questions) != 6 || !spec.Questions[0].Practice || !spec.Questions[1].Practice || spec.Questions[2].Practice {
			t.Fatalf("%s expected 2 leading practice questions out of 6, got len=%d", tc.meta, len(spec.Questions))
		}
	}
}

func TestHomemadeFrenchAliasesMultiAccountAndOAuthFallback(t *testing.T) {
	// 1. Multi-account Google Sheets URL extraction (/spreadsheets/u/0/d/... and /u/2/d/...).
	const wantID = "1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms"
	for _, raw := range []string{
		"https://docs.google.com/spreadsheets/u/0/d/" + wantID + "/edit",
		"https://docs.google.com/spreadsheets/u/2/d/" + wantID + "/edit?gid=123#gid=123",
	} {
		got, err := ExtractSheetID(raw)
		if err != nil || got != wantID {
			t.Fatalf("ExtractSheetID(%q) = (%q, %v), want %q", raw, got, err, wantID)
		}
	}

	// 2. French/Belgian homemade aliases: scoring_mode=vitesse, type=qcm/texte/nombre,
	// localized booleans VRAI/FAUX/WAAR/ONWAAR, and flexible correct_option formats.
	metaCSV := "title,default_time_sec,scoring_mode,lang\nQuiz Maison Manon,20,vitesse,fr\n"
	qCSV := "type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec,practice\n" +
		"qcm,Essai QCM,Vert,Bleu,Rouge,Jaune,Option B,,,,VRAI\n" +
		"texte,Essai Texte,,,,,,Bruxelles,,,WAAR\n" +
		"nombre,Combien de planètes ?,,,,,,8,0,,FAUX\n" +
		"qcm,Capitale de la Belgique ?,Anvers,Gand,Bruxelles,Liège,C),,,15,ONWAAR\n" +
		"vrai_faux,Le Soleil est une étoile,Vrai,Faux,,,1,,,10,false\n" +
		"qcm,Couleur du chocolat noir ?,Blanc,Noir,,,Noir,,,10,non\n" +
		"qcm,Fallback correct_answer ?,Oui,Non,,,,B,,10,non\n"

	spec, err := ParseCSV("homemade", strings.NewReader(metaCSV), strings.NewReader(qCSV))
	if err != nil {
		t.Fatalf("ParseCSV homemade French: %v", err)
	}
	if spec.ScoringMode != "speed" || spec.Lang != "fr" {
		t.Fatalf("unexpected Meta: scoring=%q lang=%q", spec.ScoringMode, spec.Lang)
	}
	if len(spec.Questions) != 7 {
		t.Fatalf("len(Questions) = %d, want 7", len(spec.Questions))
	}
	if !spec.Questions[0].Practice || !spec.Questions[1].Practice || spec.Questions[2].Practice || spec.Questions[3].Practice {
		t.Fatalf("unexpected practice flags: %+v", spec.Questions[:4])
	}
	wantIdx := []int{1, -1, -1, 2, 0, 1, 1}
	for i, w := range wantIdx {
		if spec.Questions[i].CorrectIndex != w {
			t.Fatalf("Q%d CorrectIndex = %d, want %d", i, spec.Questions[i].CorrectIndex, w)
		}
	}

	// 3. OAuth fallback: single-tab homemade Google Sheet ("Feuille 1", no Meta tab).
	singleTabSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/values:batchGet") && strings.Contains(r.URL.RawQuery, "ranges=Meta&ranges=Questions"):
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Unable to parse range: Meta","status":"INVALID_ARGUMENT"}}`))
		case strings.Contains(r.URL.Path, "/values:batchGet"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"valueRanges":[{"values":[["question","option_a","option_b","correct_option"],[" Homemade Q1?","Yes","No","A"]]}]}`))
		case strings.HasPrefix(r.URL.Path, "/v4/spreadsheets/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"properties":{"title":"Manon Quiz"},"sheets":[{"properties":{"title":"Feuille 1"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer singleTabSrv.Close()

	singleSpec, err := LoadFromURLWithOAuthAndBase(context.Background(), wantID, "tok", singleTabSrv.URL)
	if err != nil {
		t.Fatalf("single-tab OAuth fallback failed: %v", err)
	}
	if singleSpec.Title != "Manon Quiz" || len(singleSpec.Questions) != 1 || singleSpec.Questions[0].CorrectIndex != 0 {
		t.Fatalf("unexpected single-tab spec: %+v", singleSpec)
	}

	// 4. OAuth friendly error when Drive Picker picks a non-native .xlsx file.
	xlsxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"This operation is not supported for this document","status":"FAILED_PRECONDITION"}}`))
	}))
	defer xlsxSrv.Close()

	_, err = LoadFromURLWithOAuthAndBase(context.Background(), wantID, "tok", xlsxSrv.URL)
	if err == nil || !strings.Contains(err.Error(), "not a native Google Sheet") {
		t.Fatalf("expected friendly .xlsx error, got: %v", err)
	}
}

func TestSafeClientStripsAuthOnCrossHostRedirectAndOAuthRejectsRedirect(t *testing.T) {
	pubClient := NewSafeHTTPClient(5 * time.Second)
	originReq, _ := http.NewRequest(http.MethodGet, "https://docs.google.com/spreadsheets/d/123", nil)
	redirReq, _ := http.NewRequest(http.MethodGet, "https://cdn.example.com/export.csv", nil)
	redirReq.Header.Set("Authorization", "Bearer secret-tok")
	redirReq.Header.Set("Cookie", "session=secret")
	if err := pubClient.CheckRedirect(redirReq, []*http.Request{originReq}); err != nil {
		t.Fatalf("unexpected error on public cross-host redirect: %v", err)
	}
	if redirReq.Header.Get("Authorization") != "" || redirReq.Header.Get("Cookie") != "" {
		t.Fatalf("expected Authorization/Cookie stripped on cross-host redirect, got %v", redirReq.Header)
	}

	oauthClient := newSafeOAuthHTTPClient(5 * time.Second)
	oauthOrigin, _ := http.NewRequest(http.MethodGet, "https://sheets.googleapis.com/v4/spreadsheets/123", nil)
	oauthOffHost, _ := http.NewRequest(http.MethodGet, "https://evil.example.com/steal", nil)
	if err := oauthClient.CheckRedirect(oauthOffHost, []*http.Request{oauthOrigin}); err == nil {
		t.Fatal("expected OAuth client to block redirect off sheets.googleapis.com")
	}
}

func BenchmarkExtractSheetID(b *testing.B) {
	urls := []string{
		"https://docs.google.com/spreadsheets/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit#gid=0",
		"https://sheets.google.com/spreadsheets/u/1/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit",
		"1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ExtractSheetID(urls[i%len(urls)]); err != nil {
			b.Fatalf("ExtractSheetID failed: %v", err)
		}
	}
}

func BenchmarkParseCSV(b *testing.B) {
	metaCSV := "title,default_time_sec,scoring_mode,lang\nBench Quiz,20,speed,en\n"
	var qBuilder strings.Builder
	qBuilder.WriteString("type,question,option_a,option_b,option_c,option_d,correct_option,correct_answer,tolerance,time_sec\n")
	for i := 0; i < 20; i++ {
		switch i % 3 {
		case 0:
			qBuilder.WriteString("mcq,Sample MCQ question?,Alpha,Beta,Gamma,Delta,B,,,20\n")
		case 1:
			qBuilder.WriteString("text,Capital of France?,,,,,,Paris|paris,,15\n")
		default:
			qBuilder.WriteString("number,Estimate Pi?,,,,,,3.14,0.05,15\n")
		}
	}
	qCSV := qBuilder.String()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := ParseCSV("bench-sheet", strings.NewReader(metaCSV), strings.NewReader(qCSV)); err != nil {
			b.Fatalf("ParseCSV failed: %v", err)
		}
	}
}

func BenchmarkNormalizeImageURL(b *testing.B) {
	inputs := []string{
		"https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUvWxYz/view?usp=sharing",
		"https://www.dropbox.com/s/abc123def456/photo.png?dl=0",
		"gs://example-bucket/quiz/banner.webp",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = NormalizeImageURL(inputs[i%len(inputs)])
	}
}
