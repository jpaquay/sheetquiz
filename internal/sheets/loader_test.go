package sheets

import (
	"context"
	"errors"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
